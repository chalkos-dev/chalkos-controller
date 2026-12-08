package controllers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
)

// A job that failed before the engine saved a record is an attempt, one refused on a degraded
// cluster a degraded one; a Lease held elsewhere and a run that saved its record are none.
func TestAttemptOf(t *testing.T) {
	at := time.Now()
	degraded := fmt.Errorf("start: %w", engine.ErrDegraded)
	if a := attemptOf(at, &notStarted{err: degraded, msg: "c: cluster health degraded"}); a == nil || !a.Degraded || a.Err != "c: cluster health degraded" || !a.At.Equal(at) {
		t.Errorf("degraded: %+v", a)
	}
	if a := attemptOf(at, &notStarted{err: errors.New("plan"), msg: "plan"}); a == nil || a.Degraded {
		t.Errorf("failed to plan: %+v", a)
	}
	for _, err := range []error{nil, &enginekube.HeldError{Lease: "l", Holder: "chalkctl/alice@x1"}, &engine.StoppedError{ID: "c-1", After: "n1"}} {
		if a := attemptOf(at, err); a != nil {
			t.Errorf("attemptOf(%v) = %+v", err, a)
		}
	}
}

// A node counts as Updating while the cluster's last run runs and the node is part way through
// it; a stopped run leaves it as it is, and no run of another ID changes it.
func TestUpdating(t *testing.T) {
	u := &v1.MachineUpdate{Run: "c-1", State: string(engine.Staging)}
	for _, tc := range []struct {
		name string
		u    *v1.MachineUpdate
		run  *v1.ClusterRun
		want bool
	}{
		{"running", u, &v1.ClusterRun{ID: "c-1", State: string(engine.Running)}, true},
		{"stopped", u, &v1.ClusterRun{ID: "c-1", State: string(engine.Stopped)}, false},
		{"another run", u, &v1.ClusterRun{ID: "c-2", State: string(engine.Running)}, false},
		{"done", &v1.MachineUpdate{Run: "c-1", State: string(engine.Done)}, &v1.ClusterRun{ID: "c-1", State: string(engine.Running)}, false},
		{"no run", u, nil, false},
		{"no update", nil, &v1.ClusterRun{ID: "c-1", State: string(engine.Running)}, false},
	} {
		if got := updating(tc.u, tc.run); got != tc.want {
			t.Errorf("%s: updating = %t", tc.name, got)
		}
	}
}

// A job that fails before the Lease is held, as on an API server that does not answer, failed to
// start: it waits before it is tried again. A Lease held elsewhere stays a HeldError, and a
// Cluster that is gone ends the job without an error.
func TestAJobFailedBeforeTheLeaseDidNotStart(t *testing.T) {
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	c := &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "c"}}
	key := client.ObjectKeyFromObject(c)
	down := errors.New("the API server does not answer")
	for _, tc := range []struct {
		name  string
		objs  []client.Object
		funcs interceptor.Funcs
		check func(error) bool
	}{
		{"cluster unread", nil, interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return down
		}}, func(err error) bool { var ns *notStarted; return errors.As(err, &ns) && errors.Is(err, down) }},
		{"lease unread", []client.Object{c}, interceptor.Funcs{Get: func(ctx context.Context, cl client.WithWatch, k client.ObjectKey, o client.Object, opts ...client.GetOption) error {
			if _, ok := o.(*v1.Cluster); ok {
				return cl.Get(ctx, k, o, opts...)
			}
			return down
		}}, func(err error) bool { var ns *notStarted; return errors.As(err, &ns) && errors.Is(err, down) }},
		{"cluster gone", nil, interceptor.Funcs{Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
			return apierrors.NewNotFound(schema.GroupResource{Group: "fleet.chalkos.dev", Resource: "clusters"}, "c")
		}}, func(err error) bool { return err == nil }},
	} {
		cl := fake.NewClientBuilder().WithScheme(s).WithObjects(tc.objs...).WithInterceptorFuncs(tc.funcs).Build()
		x := &Runner{Client: cl, Reader: cl, Executor: runs.ExecutorPrefix + "test"}
		if err := x.Execute(t.Context(), key, runs.Job{}); !tc.check(err) {
			t.Errorf("%s: Execute = %v", tc.name, err)
		}
	}
}

// The Event of a run's end holds no Secret value, whatever its state.
func TestTheEndOfARunIsRedacted(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "s3cret", "<redacted>") }
	for _, rec := range []*engine.Record{
		{ID: "c-1", State: engine.Stopped, Reason: "s3cret"},
		{ID: "c-1", State: engine.FencedOut, Reason: "s3cret"},
		{ID: "c-1", State: engine.Failed},
	} {
		r := events.NewFakeRecorder(1)
		(&Runner{Recorder: r}).ended(&v1.Cluster{}, rec, errors.New("s3cret"), redact)
		if e := <-r.Events; strings.Contains(e, "s3cret") {
			t.Errorf("%s: %s", rec.State, e)
		}
	}
}

// A read counts for a Machine whose status shows what the read found: a cached Machine that
// still shows an older read does not take the newer read's time.
func TestObservationsMatchTheStatus(t *testing.T) {
	key := client.ObjectKey{Namespace: "ns", Name: "n1"}
	var o Observations
	at := time.Now()
	o.set(key, at, "v2", "h2")
	if got := o.At(key, "v2", "h2"); !got.Equal(at) {
		t.Errorf("At of the status read = %v, want %v", got, at)
	}
	for _, tc := range [][2]string{{"v1", "h2"}, {"v2", "h1"}} {
		if got := o.At(key, tc[0], tc[1]); !got.IsZero() {
			t.Errorf("At(%s, %s) = %v, want zero", tc[0], tc[1], got)
		}
	}
	var none *Observations
	if got := none.At(key, "v2", "h2"); !got.IsZero() {
		t.Errorf("nil At = %v", got)
	}
}
