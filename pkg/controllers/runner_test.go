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
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
)

// A job that failed before the engine saved a record counts as an attempt, and as a degraded one if
// the cluster was degraded. A Lease held by someone else or a run with a saved record does not
// count.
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

// A node is Updating while the cluster's last run is running and the node is halfway through it. It
// is not Updating after the run has stopped, or if its progress belongs to another run.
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

// A job that fails before it has the Lease, for example because the API server does not answer,
// counts as not started and waits before it is tried again. If someone else holds the Lease, the
// error is a HeldError. If the Cluster is gone, the job ends without an error.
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

// The Event for the end of a run never contains a Secret value, whatever the state of the run.
func TestTheEndOfARunIsRedacted(t *testing.T) {
	redact := func(s string) string { return strings.ReplaceAll(s, "s3cret", "<redacted>") }
	for _, rec := range []*engine.Record{
		{ID: "c-1", State: engine.Stopped, Reason: "s3cret"},
		{ID: "c-1", State: engine.FencedOut, Reason: "s3cret"},
		{ID: "c-1", State: engine.Failed},
	} {
		r := events.NewFakeRecorder(1)
		(&Runner{Recorder: r}).ended(&v1.Cluster{}, runs.Job{Kind: engine.KindDeliver}, rec, errors.New("s3cret"), redact)
		if e := <-r.Events; strings.Contains(e, "s3cret") {
			t.Errorf("%s: %s", rec.State, e)
		}
	}
}

// The Event for the end of a maintenance job says what the job did. A failure is a warning.
func TestTheEndOfAMaintenanceJob(t *testing.T) {
	same := func(s string) string { return s }
	for _, tc := range []struct {
		job  runs.Job
		err  error
		want string
	}{
		{runs.Job{Kind: runs.KindRenew, Nodes: []string{"n1", "n2"}}, nil, "Normal RunSucceeded renewed the node certificates of n1 and n2"},
		{runs.Job{Kind: runs.KindRevocations}, nil, "Normal RunSucceeded ran the pending revocations"},
		{runs.Job{Kind: runs.KindRenew, Nodes: []string{"n1"}}, errors.New("n1 does not answer"), "Warning RunFailed n1 does not answer"},
	} {
		r := events.NewFakeRecorder(1)
		(&Runner{Recorder: r}).ended(&v1.Cluster{}, tc.job, nil, tc.err, same)
		if e := <-r.Events; e != tc.want {
			t.Errorf("%s: %q, want %q", tc.job.Kind, e, tc.want)
		}
	}
}

// JobEnded only records maintenance jobs that ended without an error.
func TestJobEndedNotesMaintenance(t *testing.T) {
	r := &ClusterReconciler{ended: make(chan event.GenericEvent, 8)}
	key := client.ObjectKey{Namespace: "ns", Name: "c"}
	r.JobEnded(key, runs.Job{Kind: runs.KindRenew}, errors.New("down"))
	r.JobEnded(key, runs.Job{Kind: engine.KindDeliver}, nil)
	if m := r.maintainedOf(key); len(m) != 0 {
		t.Fatalf("noted %v", m)
	}
	before := time.Now()
	r.JobEnded(key, runs.Job{Kind: runs.KindRevocations}, nil)
	r.JobEnded(key, runs.Job{Kind: runs.KindRenew}, nil)
	m := r.maintainedOf(key)
	if len(m) != 2 || m[runs.KindRevocations].Before(before) || m[runs.KindRenew].Before(before) {
		t.Fatalf("noted %v", m)
	}
	if m := r.maintainedOf(client.ObjectKey{Namespace: "ns", Name: "other"}); m != nil {
		t.Fatalf("another cluster: %v", m)
	}
}

// observedMachine returns the Machine n1 in the namespace ns with this UID and address.
func observedMachine(uid types.UID, addr string) *v1.Machine {
	return &v1.Machine{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "n1", UID: uid}, Spec: v1.MachineSpec{MachineSettings: v1.MachineSettings{Address: addr}}}
}

// A read only counts if the Machine's status shows the same result. A cached Machine that still
// shows an older read must not get the time of the newer one.
func TestObservationsMatchTheStatus(t *testing.T) {
	m := observedMachine("a", "10.0.0.1")
	var o Observations
	at := time.Now()
	o.set(m, at, "v2", "h2", true)
	if got := o.Of(m, "v2", "h2"); !got.At.Equal(at) {
		t.Errorf("At of the status read = %v, want %v", got.At, at)
	}
	for _, tc := range [][2]string{{"v1", "h2"}, {"v2", "h1"}} {
		if got := o.Of(m, tc[0], tc[1]); !got.At.IsZero() {
			t.Errorf("At(%s, %s) = %v, want zero", tc[0], tc[1], got.At)
		}
	}
	var none *Observations
	if got := none.Of(m, "v2", "h2"); got != (Read{}) {
		t.Errorf("nil Of = %+v", got)
	}
}

// A node without materials is unjoined until a later read finds some. A node that has not been read
// is not unjoined.
func TestObservationsUnjoined(t *testing.T) {
	m := observedMachine("a", "10.0.0.1")
	var o Observations
	if o.Of(m, "", "").Unjoined {
		t.Error("unread node unjoined")
	}
	o.set(m, time.Now(), "v1", "h1", false)
	if !o.Of(m, "", "").Unjoined {
		t.Error("node without materials not unjoined")
	}
	o.set(m, time.Now(), "v1", "h1", true)
	if o.Of(m, "", "").Unjoined {
		t.Error("node with materials unjoined")
	}
}

// An observation belongs to one Machine at one address. It must not carry over to a new Machine of
// the same name, or to the same Machine at another address, even if the node's config and image
// match.
func TestObservationsOfAnotherIncarnation(t *testing.T) {
	m := observedMachine("a", "10.0.0.1")
	var o Observations
	o.set(m, time.Now(), "v1", "h1", false)
	for name, other := range map[string]*v1.Machine{
		"created again": observedMachine("b", "10.0.0.1"),
		"moved":         observedMachine("a", "10.0.0.2"),
	} {
		if got := o.Of(other, "v1", "h1"); got != (Read{}) {
			t.Errorf("%s: %+v, want no read", name, got)
		}
	}
}

// When a Machine is gone, its read is forgotten. Otherwise Machines that are created and deleted
// repeatedly would leak memory.
func TestObservationsOfDeletedMachinesGo(t *testing.T) {
	s := runtime.NewScheme()
	if err := v1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	o := &Observations{}
	r := &MachineReconciler{Client: fake.NewClientBuilder().WithScheme(s).Build(), Observations: o}
	for i := range 100 {
		m := observedMachine(types.UID(fmt.Sprint(i)), "10.0.0.1")
		m.Name = fmt.Sprintf("n%d", i%7)
		o.set(m, time.Now(), "v1", "h1", true)
		if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(m)}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(o.at); n != 0 {
		t.Errorf("%d reads of deleted Machines kept", n)
	}
}
