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

// poolOf is the pool p of the namespace ns, listing n1 at 10.0.0.1.
func poolOf() *v1.MachinePool {
	p := pool("p", map[string]v1.MachineSettings{"n1": {Address: "10.0.0.1"}})
	p.Namespace, p.UID, p.Generation = "ns", "pool-uid", 1
	return p
}

// standalone is a Machine n1 of the namespace ns that no pool owns.
func standalone() *v1.Machine {
	m := machineOf("n1", "other", v1.MachineSettings{Address: "10.0.0.9"})
	m.Namespace, m.Labels = "ns", map[string]string{v1.LabelCluster: "c", "hand": "yes"}
	return m
}

// ownedBy is a Machine n1 of the namespace ns as the pool p created it, at the address addr.
func ownedBy(p *v1.MachinePool, addr string) *v1.Machine {
	m := machineOf("n1", p.Name, v1.MachineSettings{Address: addr})
	m.Namespace, m.Labels = "ns", map[string]string{v1.LabelCluster: "c"}
	m.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(p, v1.GroupVersion.WithKind("MachinePool"))}
	return m
}

// afterList runs between, once, after the first list of Machines.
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

// unchanged fails t unless the Machine n1 is the standalone Machine as it was created.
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

// poolConflict fails t unless the pool p reports the Machine n1 as one it does not own.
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

// TestAPoolDoesNotAdoptAMachineCreatedAfterItsList leaves alone a Machine of a name the pool lists
// that was created after the pool's list of Machines, and reports the conflict.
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

// TestAPoolDoesNotReplaceAMachineCreatedAgain does not write over a Machine created under the name
// of one the pool owned after the pool's list of Machines, and reports the conflict once it reads it.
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

// TestAPoolUpdatesItsMachine writes the pool's entry into the Machine it owns, as the previous
// release created it too, and keeps what others added to the Machine.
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
