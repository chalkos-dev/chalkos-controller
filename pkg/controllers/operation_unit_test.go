package controllers

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// A job reports only to the Operation it started with. If that one was deleted and another took its
// name, the new one sees neither the outcome nor the end of the job.
func TestAJobLeavesAReplacementOperationAlone(t *testing.T) {
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	spec := v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "c"}, Revoke: &v1.RevokeOperation{Name: "n9"}}
	started := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "revoke-n9", UID: "started"}, Spec: spec}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(started).WithStatusSubresource(&v1.Operation{}).Build()
	x := &OpRunner{Client: c, Recorder: events.NewFakeRecorder(100)}
	none := func(s string) string { return s }
	out := ops.Outcome{Phase: v1.OperationSucceeded, Reason: ops.ReasonSucceeded, Last: "revoked n9"}
	if !x.publish(t.Context(), started, out, nil, nil, none, logr.Discard()) {
		t.Fatal("the outcome did not reach the Operation the job started with")
	}
	if err := c.Delete(t.Context(), started); err != nil {
		t.Fatal(err)
	}
	replacement := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "revoke-n9", UID: "replacement"}, Spec: spec}
	if err := c.Create(t.Context(), replacement); err != nil {
		t.Fatal(err)
	}
	if x.publish(t.Context(), started, out, nil, nil, none, logr.Discard()) {
		t.Error("the outcome reached the replacement")
	}
	if err := x.ended(t.Context(), started, out, nil, none); err != nil {
		t.Fatal(err)
	}
	var got v1.Operation
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(replacement), &got); err != nil {
		t.Fatal(err)
	}
	if got.UID != "replacement" || got.Status.Phase != "" || got.Status.Last != "" {
		t.Fatalf("the replacement %s: status %+v", got.UID, got.Status)
	}
}

// If the Operation was already replaced when its job starts, the job takes no Lease and writes no
// status.
func TestAJobOfADeletedOperationLeavesTheReplacementAlone(t *testing.T) {
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	spec := v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "c"}, Revoke: &v1.RevokeOperation{Name: "n9"}}
	replacement := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "revoke-n9", UID: "replacement"}, Spec: spec}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(replacement).WithStatusSubresource(&v1.Operation{}).Build()
	x := &OpRunner{Client: c, Reader: c, Recorder: events.NewFakeRecorder(100), Executor: "controller/test"}
	job := ops.Job{Name: "revoke-n9", UID: "deleted", Spec: spec}
	if err := x.Execute(t.Context(), client.ObjectKeyFromObject(replacement), job); err != nil {
		t.Fatal(err)
	}
	var got v1.Operation
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(replacement), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != "" || got.Status.Executor != "" {
		t.Fatalf("the replacement: status %+v", got.Status)
	}
}

// A refresh's outcome carries its refresh time and clears the retry record in the same write, so
// the new versions never stand beside the old refresh time.
func TestARefreshPublishesItsRefreshTimeWithItsVersions(t *testing.T) {
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	before := metav1.NewTime(metav1.Now().Add(-time.Hour))
	op := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "issue", UID: "issue"},
		Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "c"}, Run: &v1.RunOperation{Operation: "issue"}},
		Status: v1.OperationStatus{Phase: v1.OperationSucceeded, Refreshed: &before,
			Retry: &v1.OperationRetry{At: before, Error: "the last refresh failed"}}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(op).WithStatusSubresource(&v1.Operation{}).Build()
	x := &OpRunner{Client: c, Recorder: events.NewFakeRecorder(100)}
	now := metav1.Now().Rfc3339Copy()
	out := ops.Outcome{Phase: v1.OperationSucceeded, Reason: ops.ReasonSucceeded, Materials: []v1.MaterialVersion{{Name: "ca", Issuer: "sha256:0123456789ab"}}}
	if !x.publish(t.Context(), op, out, nil, &now, func(s string) string { return s }, logr.Discard()) {
		t.Fatal("the outcome did not reach the Operation")
	}
	var got v1.Operation
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(op), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Status.Materials) != 1 || got.Status.Retry != nil || got.Status.Refreshed == nil || !got.Status.Refreshed.Equal(&now) {
		t.Fatalf("status %+v", got.Status)
	}
}

// The cache can still show an Operation as running after its job has written the end. The reconciler
// must not start the Operation again then, nor skip the wait after a failed attempt.
func TestAStaleCacheStartsNoEndedJobAgain(t *testing.T) {
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	for name, status := range map[string]v1.OperationStatus{
		"succeeded": {Phase: v1.OperationSucceeded, Started: &now, Finished: &now},
		"failed":    {Phase: v1.OperationFailed, Started: &now, Finished: &now},
		"retries":   {Phase: v1.OperationPaused, Started: &now, Retry: &v1.OperationRetry{At: now, Error: "no answer"}},
	} {
		t.Run(name, func(t *testing.T) {
			reads := func(status v1.OperationStatus) client.Client {
				return fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&v1.Operation{}).WithObjects(
					&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "c"}},
					&v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "issue", UID: "issue"},
						Spec:   v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "c"}, Run: &v1.RunOperation{Operation: "issue"}},
						Status: status}).Build()
			}
			// A job runs until the test ends, so Active shows whether one was started.
			jobs := &runs.Manager[ops.Job]{Execute: func(ctx context.Context, _ client.ObjectKey, _ ops.Job) error {
				<-ctx.Done()
				return nil
			}}
			go func() { _ = jobs.Start(t.Context()) }()
			for !jobs.Run(client.ObjectKey{Name: "started"}, ops.Job{}) {
				time.Sleep(time.Millisecond)
			}
			r := &OperationReconciler{Client: reads(v1.OperationStatus{Phase: v1.OperationRunning, Started: &now}), SecretReader: reads(status),
				Recorder: events.NewFakeRecorder(100), Ops: jobs, RetryAfter: time.Hour, History: time.Hour}
			key := client.ObjectKey{Namespace: "ns", Name: "issue"}
			if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: key}); err != nil {
				t.Fatal(err)
			}
			if _, ok := jobs.Active(key); ok {
				t.Error("the Operation was started again")
			}
		})
	}
}

// If the phase changes after the reconciler has read the Operation, its decision is outdated and
// must not overwrite the new phase.
func TestAnOutdatedDecisionLeavesThePhase(t *testing.T) {
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	op := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "revoke-n9", UID: "revoke-n9"},
		Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "c"}, Revoke: &v1.RevokeOperation{Name: "n9"}}}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(op).WithStatusSubresource(&v1.Operation{}).Build()
	running := op.DeepCopy()
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(op), running); err != nil {
		t.Fatal(err)
	}
	running.Status.Phase = v1.OperationRunning
	if err := c.Status().Update(t.Context(), running); err != nil {
		t.Fatal(err)
	}
	r := &OperationReconciler{Client: c}
	if err := r.decided(t.Context(), op, ops.Decision{Phase: v1.OperationPending, Reason: ops.ReasonClusterPaused, Message: "the cluster c is paused"}); err != nil {
		t.Fatal(err)
	}
	var got v1.Operation
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(op), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != v1.OperationRunning || len(got.Status.Conditions) != 0 {
		t.Fatalf("status %+v, want it unchanged", got.Status)
	}
}
