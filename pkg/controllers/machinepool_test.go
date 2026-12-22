package controllers_test

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
)

// poolOf returns the pool p in the namespace ns, which lists n1 at 10.0.0.1.
func poolOf() *v1.MachinePool {
	p := pool("p", map[string]v1.MachineSettings{"n1": {Address: "10.0.0.1"}})
	p.Namespace, p.UID, p.Generation = "ns", "pool-uid", 1
	return p
}

// standalone returns a Machine n1 in the namespace ns that no pool owns.
func standalone() *v1.Machine {
	m := machineOf("n1", "other", v1.MachineSettings{Address: "10.0.0.9"})
	m.Namespace, m.Labels = "ns", map[string]string{v1.LabelCluster: "c", "hand": "yes"}
	return m
}

// ownedBy returns the Machine n1 as the pool p would have created it, with the address addr.
func ownedBy(p *v1.MachinePool, addr string) *v1.Machine {
	m := machineOf("n1", p.Name, v1.MachineSettings{Address: addr})
	m.Namespace, m.Labels = "ns", map[string]string{v1.LabelCluster: "c"}
	m.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(p, v1.GroupVersion.WithKind("MachinePool"))}
	return m
}

// afterList runs between once, right after the first list of Machines.
func afterList(between func(ctx context.Context, c client.WithWatch) error) *interceptor.Funcs {
	done := false
	return &interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
		if err := c.List(ctx, list, opts...); err != nil {
			return err
		}
		if _, ok := list.(*v1.MachineList); !ok || done {
			return nil
		}
		done = true
		return between(ctx, c)
	}}
}

func reconcilePool(t *testing.T, c client.Client) error {
	t.Helper()
	_, err := (&controllers.MachinePoolReconciler{Client: c}).Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "ns", Name: "p"}})
	return err
}

// unchanged fails t if the standalone Machine n1 was changed.
func unchanged(t *testing.T, c client.Client) {
	t.Helper()
	var m v1.Machine
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ns", Name: "n1"}, &m); err != nil {
		t.Fatal(err)
	}
	want := standalone()
	if len(m.OwnerReferences) > 0 || !equality.Semantic.DeepEqual(m.Labels, want.Labels) || !equality.Semantic.DeepEqual(m.Spec, want.Spec) {
		t.Errorf("the pool changed the Machine it does not own: %+v %+v %+v", m.OwnerReferences, m.Labels, m.Spec)
	}
}

// poolConflict fails t unless the pool p reports that it does not own the Machine n1.
func poolConflict(t *testing.T, c client.Client) {
	t.Helper()
	var p v1.MachinePool
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ns", Name: "p"}, &p); err != nil {
		t.Fatal(err)
	}
	if err := ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonMachineConflict,
		"the Machines n1 exist, and the pool does not own them; delete them or remove them from machines"); err != nil {
		t.Error(err)
	}
}

// TestAPoolDoesNotAdoptAMachineCreatedAfterItsList: a Machine with a listed name that appears after
// the pool read its Machines is reported as a conflict and not changed.
func TestAPoolDoesNotAdoptAMachineCreatedAfterItsList(t *testing.T) {
	c := fakeClient(t, afterList(func(ctx context.Context, c client.WithWatch) error {
		return c.Create(ctx, standalone())
	}), poolOf())
	if err := reconcilePool(t, c); err != nil {
		t.Fatal(err)
	}
	unchanged(t, c)
	poolConflict(t, c)
}

// TestAPoolDoesNotReplaceAMachineCreatedAgain: after the pool listed its Machines, one of them is
// deleted and someone else creates another with the same name. The pool must not overwrite it, and
// reports the conflict once it reads it.
func TestAPoolDoesNotReplaceAMachineCreatedAgain(t *testing.T) {
	p := poolOf()
	c := fakeClient(t, afterList(func(ctx context.Context, c client.WithWatch) error {
		if err := c.Delete(ctx, ownedBy(p, "10.0.0.2")); err != nil {
			return err
		}
		return c.Create(ctx, standalone())
	}), p, ownedBy(p, "10.0.0.2"))
	if err := reconcilePool(t, c); !apierrors.IsConflict(err) {
		t.Fatalf("Reconcile = %v, want a conflict", err)
	}
	unchanged(t, c)
	if err := reconcilePool(t, c); err != nil {
		t.Fatal(err)
	}
	unchanged(t, c)
	poolConflict(t, c)
}

// TestAPoolUpdatesItsMachine: the pool updates a Machine it owns, including one created by the
// previous release, and keeps what others have added to it.
func TestAPoolUpdatesItsMachine(t *testing.T) {
	p := poolOf()
	m := ownedBy(p, "10.0.0.2")
	m.Spec.Locked = true
	m.Labels["team"] = "a"
	m.Annotations = map[string]string{"note": "x"}
	m.Finalizers = []string{controllers.FinalizerRemove}
	c := fakeClient(t, nil, p, m)
	if err := reconcilePool(t, c); err != nil {
		t.Fatal(err)
	}
	var got v1.Machine
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(m), &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Address != "10.0.0.1" || got.Spec.Locked || got.Labels["team"] != "a" || got.Labels[v1.LabelCluster] != "c" ||
		got.Annotations["note"] != "x" || len(got.Finalizers) != 1 || !metav1.IsControlledBy(&got, p) {
		t.Errorf("Machine n1: %+v %+v", got.ObjectMeta, got.Spec)
	}
}
