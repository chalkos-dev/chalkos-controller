package controllers

import (
	"errors"
	"testing"
	"time"

	"github.com/go-logr/logr"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// A job writes into the Operation it started with alone: once that one is deleted and another of
// the name takes its place, neither the outcome nor the end of the job reaches the replacement.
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

// A job started for an Operation that was deleted since, and replaced by another of the name,
// leaves the replacement alone: it takes no Lease and writes no status.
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
