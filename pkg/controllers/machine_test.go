package controllers_test

import (
	"fmt"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// condition checks a condition in conditions.
func condition(conditions []metav1.Condition, typ string, status metav1.ConditionStatus, reason string) error {
	c := meta.FindStatusCondition(conditions, typ)
	if c == nil || c.Status != status || c.Reason != reason {
		return fmt.Errorf("%s = %+v, want %s %s", typ, c, status, reason)
	}
	return nil
}

// machine reads the Machine name in ns and runs check on it.
func machine(t *testing.T, ns, name string, check func(m *v1.Machine) error) error {
	var m v1.Machine
	if err := get(t, ns, name, &m); err != nil {
		return err
	}
	if err := check(&m); err != nil {
		return fmt.Errorf("Machine %s: %w", name, err)
	}
	return nil
}

// TestObserveAnInstalledNode: the Machine's status shows the node's image and its certificate's
// expiry and renewal time. UpToDate is unknown because the node reports no running config. The
// Machine must have the remove finalizer as soon as its status says Installed.
func TestObserveAnInstalledNode(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, secrets, "n1")
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), withStore(clusterObj("c"), "site-secrets"),
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		pool("p", map[string]v1.MachineSettings{"n1": {Address: n.Addr}}),
	)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineRunning || m.Status.OS == nil || m.Status.OS.RootHash != nodetest.RootHash ||
				m.Status.OS.CertificateNotAfter == nil || !m.Status.OS.CertificateNotAfter.After(time.Now()) ||
				m.Status.OS.CertificateRenewAt == nil || !m.Status.OS.CertificateRenewAt.Before(m.Status.OS.CertificateNotAfter) {
				return fmt.Errorf("status = %+v, os %+v", m.Status, m.Status.OS)
			}
			if err := condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionTrue, controllers.ReasonInstalled); err != nil {
				return err
			}
			// The finalizer must be added before the status says Installed.
			if !controllerutil.ContainsFinalizer(m, controllers.FinalizerRemove) {
				t.Fatalf("Installed without the remove finalizer: %v", m.Finalizers)
			}
			if err := condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionTrue, controllers.ReasonReachable); err != nil {
				return err
			}
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionUnknown, controllers.ReasonNotObserved)
		})
	})
}

// TestObserveNodesNotInstalledOrUnreachable: a Machine is in the phase Maintenance if its node
// waits in maintenance mode, not ready if the node does not answer or is another node, and pending
// if it has no address.
func TestObserveNodesNotInstalledOrUnreachable(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	maintenance, _ := nodetest.Maintenance(t, secrets)
	other := nodetest.Installed(t, secrets, "n9")
	silent := nodetest.Silent(t)
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), withStore(clusterObj("c"), "site-secrets"),
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		pool("p", map[string]v1.MachineSettings{
			"n1": {Address: "127.0.0.1:1"}, "n2": {}, "n3": {Address: maintenance.Addr}, "n4": {Address: other.Addr}, "n5": {Address: silent},
		}),
	)
	eventually(t, func() error {
		if err := machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineUnreachable {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			return condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonUnreachable)
		}); err != nil {
			return err
		}
		if err := machine(t, ns, "n2", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionAddressKnown, metav1.ConditionFalse, controllers.ReasonNoAddress)
		}); err != nil {
			return err
		}
		if err := machine(t, ns, "n3", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineMaintenance {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			// The controller tries to install the node but cannot read the pool's image.
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, node.ReasonImageUnreadable)
		}); err != nil {
			return err
		}
		if err := machine(t, ns, "n4", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineUnreachable {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			return condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonOtherNode)
		}); err != nil {
			return err
		}
		// The node accepts the connection but never answers, so the read ends with the call
		// timeout.
		return machine(t, ns, "n5", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonUnreachable)
		})
	})
}

// TestUpToDateComparesTheRunningConfig: a Machine is up to date if its node runs the desired
// config, and drifts if it runs another one. When the node disappears, the phase becomes
// Unreachable and UpToDate unknown, and the rest of the status stays. When it answers again, the
// Machine is Running.
func TestUpToDateComparesTheRunningConfig(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	want := version(t, secretDoc("a"), secretDoc("c"))
	n1 := nodetest.Running(t, secrets, "n1", want)
	n2 := nodetest.Running(t, secrets, "n2", "v0")
	// The cluster is paused so that no run delivers n2's desired config.
	c := withStore(clusterObj("c"), "site-secrets")
	c.Spec.Paused = true
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), c,
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		pool("p", map[string]v1.MachineSettings{"n1": {Address: n1.Addr}, "n2": {Address: n2.Addr}}),
	)
	eventually(t, func() error {
		if err := machine(t, ns, "n1", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionTrue, controllers.ReasonUpToDate)
		}); err != nil {
			return err
		}
		return machine(t, ns, "n2", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionFalse, controllers.ReasonConfigDrift)
		})
	})
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) {
		p.Spec.Machines["n1"] = v1.MachineSettings{Address: "127.0.0.1:1"}
	})
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if err := condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonUnreachable); err != nil {
				return err
			}
			if m.Status.Phase != v1.MachineUnreachable || m.Status.OS == nil || m.Status.OS.RootHash != nodetest.RootHash || m.Status.Config.Running != want {
				return fmt.Errorf("status %+v, os %+v: want phase Unreachable and the last read kept", m.Status, m.Status.OS)
			}
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionUnknown, controllers.ReasonNotObserved)
		})
	})
	// A successful read must set the phase again.
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) {
		p.Spec.Machines["n1"] = v1.MachineSettings{Address: n1.Addr}
	})
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineRunning {
				return fmt.Errorf("phase %s, want Running", m.Status.Phase)
			}
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionTrue, controllers.ReasonUpToDate)
		})
	})
}

// TestDesiredRootHashFromThePoolsImage: the Machines' status shows the root hash of their pool's
// image. A node that runs another image is not up to date.
func TestDesiredRootHashFromThePoolsImage(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	// The node must run a config, because nothing is compared without one (NotObserved).
	n := nodetest.Running(t, secrets, "n1", "sha256:running")
	// The cluster is paused so that no run upgrades n1.
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n.Addr}, true)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.DesiredRootHash != otherRootHash {
				return fmt.Errorf("os %+v", m.Status.OS)
			}
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionFalse, controllers.ReasonImageDrift)
		})
	})
}

// TestNoSecretsStore: a Machine is not ready while the cluster's secrets store is missing.
func TestNoSecretsStore(t *testing.T) {
	ns := namespace(t)
	n := nodetest.Installed(t, nodetest.Secrets(t, "c"), "n1")
	create(t, ns, withStore(clusterObj("c"), "missing"),
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		pool("p", map[string]v1.MachineSettings{"n1": {Address: n.Addr}}),
	)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonNoSecrets)
		})
	})
}

// finalized checks that the Machine name in ns has the remove finalizer.
func finalized(t *testing.T, ns, name string) func() error {
	return func() error {
		return machine(t, ns, name, func(m *v1.Machine) error {
			if !controllerutil.ContainsFinalizer(m, controllers.FinalizerRemove) {
				return fmt.Errorf("finalizers %v", m.Finalizers)
			}
			return nil
		})
	}
}

// TestDeletingAMachineRetiresItsName: an installed Machine has the remove finalizer. Deleting it
// creates the remove Operation, which retires the name. The Machine is gone once the Operation has
// succeeded.
func TestDeletingAMachineRetiresItsName(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	// Both nodes already run their desired config and image, so no run starts.
	n1 := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	w3 := nodetest.Delivered(t, secrets, "w3", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, false)
	// A hand-written Machine of the pool. The pool does not list it.
	create(t, ns, machineOf("w3", "p", v1.MachineSettings{Address: w3.Addr}))
	eventually(t, finalized(t, ns, "w3"))
	atRest(t, ns)
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "w3", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, phaseOf(t, ns, "w3-remove", v1.OperationSucceeded, ops.ReasonSucceeded))
	eventually(t, func() error {
		if err := get(t, ns, "w3", &v1.Machine{}); !apierrors.IsNotFound(err) {
			return fmt.Errorf("the Machine stays: %v", err)
		}
		return nil
	})
	if !storeOf(t, ns).IsRetired("w3") {
		t.Fatal("w3 is not retired")
	}
	var o v1.Operation
	if err := get(t, ns, "w3-remove", &o); err != nil {
		t.Fatal(err)
	}
	if o.Labels[controllers.LabelMachine] != "w3" || o.Labels[ops.LabelCreatedBy] != ops.CreatedBy || len(o.OwnerReferences) != 1 || o.OwnerReferences[0].Name != "c" {
		t.Errorf("the remove Operation: labels %v, owners %+v", o.Labels, o.OwnerReferences)
	}
}

// TestADeletedMachineItsPoolListsWaits: a deleted Machine waits, and says so, while its pool still
// lists it inline. Otherwise the pool would create a node with the same name again.
func TestADeletedMachineItsPoolListsWaits(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n := nodetest.Installed(t, secrets, "n1")
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n.Addr}, true)
	eventually(t, finalized(t, ns, "n1"))
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "n1", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineRemoving {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			return condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonStillListed)
		})
	})
	if err := get(t, ns, "n1-remove", &v1.Operation{}); !apierrors.IsNotFound(err) {
		t.Fatalf("a remove Operation exists: %v", err)
	}
}

// TestDeletingAPoolInTheForegroundRemovesItsMachines: with foreground deletion, the pool still
// exists and lists its machines while its Machines are deleted. The installed Machine must be
// removed anyway, and the pool must not create it again.
//
// envtest has no garbage collector. The test imitates it by holding the pool with a finalizer and
// deleting the Machine itself.
func TestDeletingAPoolInTheForegroundRemovesItsMachines(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n1 := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, false)
	eventually(t, finalized(t, ns, "n1"))
	atRest(t, ns)
	const foreground = "test.chalkos.dev/foreground"
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) { controllerutil.AddFinalizer(p, foreground) })
	if err := k8sClient.Delete(t.Context(), &v1.MachinePool{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "n1", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, phaseOf(t, ns, "n1-remove", v1.OperationSucceeded, ops.ReasonSucceeded))
	gone := func(obj client.Object, name string) func() error {
		return func() error {
			if err := get(t, ns, name, obj); !apierrors.IsNotFound(err) {
				return fmt.Errorf("%s stays: %v", name, err)
			}
			return nil
		}
	}
	eventually(t, gone(&v1.Machine{}, "n1"))
	if !storeOf(t, ns).IsRetired("n1") {
		t.Fatal("n1 is not retired")
	}
	// The garbage collector would delete the pool once its Machines are gone.
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) { controllerutil.RemoveFinalizer(p, foreground) })
	eventually(t, gone(&v1.MachinePool{}, "p"))
	if err := get(t, ns, "n1", &v1.Machine{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the pool created n1 again: %v", err)
	}
}

// TestDeletingAMachineReplacesAnEarlierMachinesRemove: a finished Operation <machine>-remove is
// left over from an earlier Machine with the same name in another Cluster. It did not remove this
// Machine's node, so the controller deletes it and creates a new one, which retires the name in
// this Machine's cluster.
func TestDeletingAMachineReplacesAnEarlierMachinesRemove(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n1 := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	w3 := nodetest.Delivered(t, secrets, "w3", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, false)
	// Left over from an earlier Machine, whose cluster old is gone.
	earlier := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Name: "w3-remove",
		Labels: map[string]string{controllers.LabelMachine: "w3", controllers.LabelMachineUID: "0b3e5d1e-0000-0000-0000-000000000000", ops.LabelCreatedBy: ops.CreatedBy}},
		Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "old"}, Remove: &v1.NameOperation{Name: "w3"}}}
	create(t, ns, earlier)
	eventually(t, phaseOf(t, ns, "w3-remove", v1.OperationPending, ops.ReasonClusterUnknown))
	if err := setStatus(t, ns, "w3-remove", func(o *v1.Operation) { o.Status.Phase = v1.OperationSucceeded }); err != nil {
		t.Fatal(err)
	}
	create(t, ns, machineOf("w3", "p", v1.MachineSettings{Address: w3.Addr}))
	eventually(t, finalized(t, ns, "w3"))
	atRest(t, ns)
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "w3", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		if err := get(t, ns, "w3", &v1.Machine{}); !apierrors.IsNotFound(err) {
			return fmt.Errorf("the Machine stays: %v", err)
		}
		return nil
	})
	var o v1.Operation
	if err := get(t, ns, "w3-remove", &o); err != nil || o.UID == earlier.UID || o.Spec.ClusterRef.Name != "c" {
		t.Fatalf("w3-remove: cluster %s, the earlier one %t: %v", o.Spec.ClusterRef.Name, o.UID == earlier.UID, err)
	}
	if !storeOf(t, ns).IsRetired("w3") {
		t.Fatal("w3 is not retired")
	}
}

// TestADeletedMachineLeavesAnotherOperationOfItsRemoveName: the name of the remove Operation is
// taken by an unrelated Operation, here a revoke that a user created. The controller reports this
// and does not delete that Operation. It removes the node once the name is free.
func TestADeletedMachineLeavesAnotherOperationOfItsRemoveName(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n1 := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	w3 := nodetest.Delivered(t, secrets, "w3", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, false)
	create(t, ns, &v1.Operation{ObjectMeta: metav1.ObjectMeta{Name: "w3-remove"},
		Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "old"}, Revoke: &v1.RevokeOperation{Name: "w3"}}})
	eventually(t, phaseOf(t, ns, "w3-remove", v1.OperationPending, ops.ReasonClusterUnknown))
	if err := setStatus(t, ns, "w3-remove", func(o *v1.Operation) { o.Status.Phase = v1.OperationSucceeded }); err != nil {
		t.Fatal(err)
	}
	var occupant v1.Operation
	if err := get(t, ns, "w3-remove", &occupant); err != nil {
		t.Fatal(err)
	}
	create(t, ns, machineOf("w3", "p", v1.MachineSettings{Address: w3.Addr}))
	eventually(t, finalized(t, ns, "w3"))
	atRest(t, ns)
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "w3", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		return machine(t, ns, "w3", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonRemoveNameTaken)
		})
	})
	var o v1.Operation
	if err := get(t, ns, "w3-remove", &o); err != nil || o.UID != occupant.UID {
		t.Fatalf("the occupant is gone: %v", err)
	}
	if err := k8sClient.Delete(t.Context(), &o); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		if err := get(t, ns, "w3", &v1.Machine{}); !apierrors.IsNotFound(err) {
			return fmt.Errorf("the Machine stays: %v", err)
		}
		return nil
	})
	if !storeOf(t, ns).IsRetired("w3") {
		t.Fatal("w3 is not retired")
	}
}
