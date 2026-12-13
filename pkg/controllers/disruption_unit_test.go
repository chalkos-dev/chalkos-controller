package controllers

import (
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// disruptFixture is a Machine n1 of the cluster c and its disrupt Operations of the names,
// Running, in a fake API server.
type disruptFixture struct {
	t   *testing.T
	c   client.Client
	rec events.EventRecorder
	m   client.ObjectKey
}

func newDisruptFixture(t *testing.T, names ...string) *disruptFixture {
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	objs := []client.Object{&v1.Machine{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "n1"}, Spec: v1.MachineSpec{ClusterRef: v1.LocalRef{Name: "c"}}}}
	now := metav1.Now()
	for _, name := range names {
		objs = append(objs, &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: name},
			Spec:   v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "c"}, Disrupt: &v1.NameOperation{Name: "n1"}},
			Status: v1.OperationStatus{Phase: v1.OperationRunning, Started: &now}})
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&v1.Machine{}, &v1.Operation{}).Build()
	return &disruptFixture{t: t, c: c, rec: events.NewFakeRecorder(10), m: client.ObjectKey{Namespace: "ns", Name: "n1"}}
}

func (f *disruptFixture) op(name string) *v1.Operation {
	f.t.Helper()
	var o v1.Operation
	if err := f.c.Get(f.t.Context(), client.ObjectKey{Namespace: "ns", Name: name}, &o); err != nil {
		f.t.Fatal(err)
	}
	return &o
}

// queue has the Operation name wait for the Lease.
func (f *disruptFixture) queue(name string) {
	f.t.Helper()
	op := f.op(name)
	op.Status.Phase, op.Status.Started = v1.OperationPending, nil
	if err := f.c.Status().Update(f.t.Context(), op); err != nil {
		f.t.Fatal(err)
	}
}

func (f *disruptFixture) approve(name string) {
	f.t.Helper()
	d := &machineDisruption{client: f.c, reader: f.c, recorder: f.rec, op: client.ObjectKey{Namespace: "ns", Name: name}, machine: f.m}
	if err := d.Approve(f.t.Context(), "firmware"); err != nil {
		f.t.Fatal(err)
	}
}

// end ends the Operation name with reason, as its job does, marks it Succeeded, and checks the
// reason of the Machine's Disruption condition after.
func (f *disruptFixture) end(name, reason, want string) {
	f.t.Helper()
	op := f.op(name)
	out := ops.Outcome{Phase: v1.OperationSucceeded, Reason: reason, Message: "the end of " + name}
	if err := disruptionEnded(f.t.Context(), f.c, f.c, f.rec, op, out); err != nil {
		f.t.Fatal(err)
	}
	op.Status.Phase = v1.OperationSucceeded
	if err := f.c.Status().Update(f.t.Context(), op); err != nil {
		f.t.Fatal(err)
	}
	f.is(want)
}

func (f *disruptFixture) is(want string) {
	f.t.Helper()
	var m v1.Machine
	if err := f.c.Get(f.t.Context(), f.m, &m); err != nil {
		f.t.Fatal(err)
	}
	if c := meta.FindStatusCondition(m.Status.Conditions, api.ConditionDisruption); c == nil || c.Reason != want {
		f.t.Fatalf("Disruption %+v, want %s", c, want)
	}
}

// The end of a disrupt Operation leaves alone an approval that another Operation of the Machine
// gave since, and the end of that one ends it.
func TestAnOlderDisruptOperationLeavesANewerApproval(t *testing.T) {
	f := newDisruptFixture(t, "n1-disrupt", "n1-firmware")
	f.approve("n1-disrupt")
	f.approve("n1-firmware")
	f.end("n1-disrupt", DisruptionDone, DisruptionApproved)
	f.end("n1-firmware", DisruptionDone, DisruptionDone)
}

// An Operation that ended holds nothing: a later one whose request cleared before it approved
// ends the Machine Cancelled. While the later one waits, the earlier one ends its approval.
func TestAnEndedDisruptOperationHoldsNothing(t *testing.T) {
	f := newDisruptFixture(t, "n1-firmware", "n1-disrupt")
	f.queue("n1-disrupt")
	f.approve("n1-firmware")
	f.end("n1-firmware", DisruptionDone, DisruptionDone)
	if _, err := setPending(t.Context(), f.c, f.m, "Operation n1-disrupt holds the node"); err != nil {
		t.Fatal(err)
	}
	f.is(DisruptionPending)
	f.end("n1-disrupt", DisruptionCancelled, DisruptionCancelled)
}

// An Operation that never started holds nothing: a request that cleared before its Operation
// approved ends the Machine Cancelled.
func TestAnOperationThatNeverStartedHoldsNothing(t *testing.T) {
	f := newDisruptFixture(t, "n1-disrupt")
	waiting := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "n1-waiting"},
		Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "c"}, Disrupt: &v1.NameOperation{Name: "n1"}}}
	if err := f.c.Create(t.Context(), waiting); err != nil {
		t.Fatal(err)
	}
	if _, err := setPending(t.Context(), f.c, f.m, "Operation n1-disrupt holds the node"); err != nil {
		t.Fatal(err)
	}
	f.end("n1-disrupt", DisruptionCancelled, DisruptionCancelled)
}

// An Operation of another cluster holds nothing, though it started and runs: a request that
// cleared before its Operation approved ends the Machine Cancelled.
func TestAnOperationOfAnotherClusterHoldsNothing(t *testing.T) {
	f := newDisruptFixture(t, "n1-disrupt")
	now := metav1.Now()
	elsewhere := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "n1-elsewhere"},
		Spec:   v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "nowhere"}, Disrupt: &v1.NameOperation{Name: "n1"}},
		Status: v1.OperationStatus{Phase: v1.OperationRunning, Started: &now}}
	if err := f.c.Create(t.Context(), elsewhere); err != nil {
		t.Fatal(err)
	}
	if _, err := setPending(t.Context(), f.c, f.m, "Operation n1-disrupt holds the node"); err != nil {
		t.Fatal(err)
	}
	f.end("n1-disrupt", DisruptionCancelled, DisruptionCancelled)
}
