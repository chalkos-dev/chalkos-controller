package controllers_test

import (
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// releaseCluster sets the release annotation on the Cluster c.
func releaseCluster(t *testing.T, ns string) {
	t.Helper()
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { metav1.SetMetaDataAnnotation(&c.ObjectMeta, v1.AnnotationRelease, "true") })
}

// unfinalized checks that the Machine name in ns does not have the remove finalizer.
func unfinalized(t *testing.T, ns, name string) func() error {
	return func() error {
		return machine(t, ns, name, func(m *v1.Machine) error {
			if controllerutil.ContainsFinalizer(m, controllers.FinalizerRemove) {
				return fmt.Errorf("finalizers %v", m.Finalizers)
			}
			return nil
		})
	}
}

// goneAndKept deletes the Machine name in ns and waits until it is gone. It then checks that there
// is no remove Operation and that the name has not been retired.
func goneAndKept(t *testing.T, ns, name string) {
	t.Helper()
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		if err := get(t, ns, name, &v1.Machine{}); !apierrors.IsNotFound(err) {
			return fmt.Errorf("the Machine stays: %v", err)
		}
		return nil
	})
	if err := get(t, ns, name+"-remove", &v1.Operation{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a remove Operation exists: %v", err)
	}
	if storeOf(t, ns).IsRetired(name) {
		t.Fatalf("%s was retired", name)
	}
}

// The Machines of a released Cluster lose the remove finalizer. Deleting one creates no remove
// Operation and does not retire its name.
func TestAReleasedClusterLetsGoOfItsMachines(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n1 := nodetest.Installed(t, secrets, "n1")
	w3 := nodetest.Installed(t, secrets, "w3")
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, true)
	create(t, ns, machineOf("w3", "p", v1.MachineSettings{Address: w3.Addr}))
	eventually(t, finalized(t, ns, "w3"))
	releaseCluster(t, ns)
	eventually(t, unfinalized(t, ns, "w3"))
	goneAndKept(t, ns, "w3")
}

// A Machine that was deleted while its cluster was paused waits for its remove Operation. Releasing
// the cluster deletes the Operation and lets the Machine go without the remove phase.
func TestReleaseDropsAWaitingRemove(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n1 := nodetest.Installed(t, secrets, "n1")
	w3 := nodetest.Installed(t, secrets, "w3")
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, true)
	create(t, ns, machineOf("w3", "p", v1.MachineSettings{Address: w3.Addr}))
	eventually(t, finalized(t, ns, "w3"))
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "w3", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, phaseOf(t, ns, "w3-remove", v1.OperationPending, ops.ReasonClusterPaused))
	releaseCluster(t, ns)
	goneAndKept(t, ns, "w3")
}

// Removing the annotation gives the Cluster back to the controller, and the next read adds the
// finalizer again.
func TestUnreleasingTakesTheMachinesBack(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n1 := nodetest.Installed(t, secrets, "n1")
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, true)
	eventually(t, finalized(t, ns, "n1"))
	releaseCluster(t, ns)
	eventually(t, unfinalized(t, ns, "n1"))
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { delete(c.Annotations, v1.AnnotationRelease) })
	eventually(t, finalized(t, ns, "n1"))
}

// releasedCondition checks the Released condition of the Cluster c.
func releasedCondition(t *testing.T, ns string, status metav1.ConditionStatus, reason string) func() error {
	return func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		return condition(c.Status.Conditions, v1.ConditionReleased, status, reason)
	}
}

// A paused Cluster with the annotation is Released once none of its Machines has the remove
// finalizer. If the Cluster is not paused, the reason is NotPaused and the controller continues as
// usual. Without the annotation, the condition is removed.
func TestTheReleasedCondition(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	// n1 already runs its desired config and image, so no run starts when the cluster is unpaused.
	n1 := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, true)
	eventually(t, finalized(t, ns, "n1"))
	releaseCluster(t, ns)
	eventually(t, releasedCondition(t, ns, metav1.ConditionTrue, controllers.ReasonReleased))
	if err := unfinalized(t, ns, "n1")(); err != nil {
		t.Fatal(err)
	}
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.Paused = false })
	eventually(t, releasedCondition(t, ns, metav1.ConditionFalse, controllers.ReasonNotPaused))
	atRest(t, ns)
	eventually(t, finalized(t, ns, "n1"))
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.Paused = true; delete(c.Annotations, v1.AnnotationRelease) })
	eventually(t, func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		if meta.FindStatusCondition(c.Status.Conditions, v1.ConditionReleased) != nil {
			return fmt.Errorf("conditions %+v", c.Status.Conditions)
		}
		return nil
	})
}

// A Machine is deleted while its cluster is paused, and the name of its remove Operation is taken
// by a revoke that a user created. Releasing the cluster must not delete that Operation. The
// Machine waits with RemoveNameTaken and goes once the Operation is gone.
func TestReleaseLeavesAnotherOperationOfTheRemoveName(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n1 := nodetest.Installed(t, secrets, "n1")
	w3 := nodetest.Installed(t, secrets, "w3")
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, true)
	create(t, ns, machineOf("w3", "p", v1.MachineSettings{Address: w3.Addr}))
	eventually(t, finalized(t, ns, "w3"))
	create(t, ns, &v1.Operation{ObjectMeta: metav1.ObjectMeta{Name: "w3-remove"},
		Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "c"}, Revoke: &v1.RevokeOperation{Name: "w3"}}})
	eventually(t, phaseOf(t, ns, "w3-remove", v1.OperationPending, ops.ReasonClusterPaused))
	var occupant v1.Operation
	if err := get(t, ns, "w3-remove", &occupant); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "w3", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	releaseCluster(t, ns)
	eventually(t, func() error {
		return machine(t, ns, "w3", func(m *v1.Machine) error {
			if c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionReady); c == nil || c.Reason != controllers.ReasonRemoveNameTaken || !strings.Contains(c.Message, "goes once") {
				return fmt.Errorf("Ready = %+v, want the released cluster's RemoveNameTaken", c)
			}
			return nil
		})
	})
	var o v1.Operation
	if err := get(t, ns, "w3-remove", &o); err != nil || o.UID != occupant.UID {
		t.Fatalf("the occupant is gone: %v", err)
	}
	if err := k8sClient.Delete(t.Context(), &o); err != nil {
		t.Fatal(err)
	}
	goneAndKept(t, ns, "w3")
}
