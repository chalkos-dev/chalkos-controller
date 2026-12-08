package controllers_test

import (
	"fmt"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

// condition checks a condition of conditions.
func condition(conditions []metav1.Condition, typ string, status metav1.ConditionStatus, reason string) error {
	c := meta.FindStatusCondition(conditions, typ)
	if c == nil || c.Status != status || c.Reason != reason {
		return fmt.Errorf("%s = %+v, want %s %s", typ, c, status, reason)
	}
	return nil
}

// machine reads the Machine of ns and checks it with check.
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

// TestObserveAnInstalledNode reads an installed node into its Machine: the image it runs, its
// certificate's expiry, and UpToDate unknown while the node reports no running config.
func TestObserveAnInstalledNode(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, secrets, "c", "n1")
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), withStore(fleetObj("f"), "site-secrets"),
		&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}},
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		pool("p", map[string]v1.MachineSettings{"n1": {Address: n.Addr}}),
	)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineRunning || m.Status.OS == nil || m.Status.OS.RootHash != nodetest.RootHash ||
				m.Status.OS.CertificateNotAfter == nil || !m.Status.OS.CertificateNotAfter.After(time.Now()) {
				return fmt.Errorf("status = %+v, os %+v", m.Status, m.Status.OS)
			}
			if err := condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionTrue, controllers.ReasonInstalled); err != nil {
				return err
			}
			if err := condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionTrue, controllers.ReasonReachable); err != nil {
				return err
			}
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionUnknown, controllers.ReasonNotObserved)
		})
	})
}

// TestObserveNodesNotInstalledOrUnreachable makes a Machine whose node waits in maintenance mode
// Maintenance, one whose node does not answer or is another node not ready, and one without an
// address pending.
func TestObserveNodesNotInstalledOrUnreachable(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	maintenance, _ := nodetest.Maintenance(t, secrets)
	other := nodetest.Installed(t, secrets, "c", "n9")
	silent := nodetest.Silent(t)
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), withStore(fleetObj("f"), "site-secrets"),
		&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}},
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
			// The controller tries to install it, and cannot read the pool's image.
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
		// The node accepts the connection and never answers: the read ends with the call timeout.
		return machine(t, ns, "n5", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonUnreachable)
		})
	})
}

// TestUpToDateComparesTheRunningConfig makes a Machine whose node runs its desired config up to
// date and one whose node runs another config drift; once the first node is gone, its phase turns
// Unreachable and its UpToDate unknown, its status keeps what the controller last read, and once
// it answers again it runs.
func TestUpToDateComparesTheRunningConfig(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	want := version(t, secretDoc("a"), secretDoc("c"))
	n1 := nodetest.Running(t, secrets, "c", "n1", want)
	n2 := nodetest.Running(t, secrets, "c", "n2", "v0")
	// The fleet is paused, so no run delivers n2's desired config.
	f := withStore(fleetObj("f"), "site-secrets")
	f.Spec.Paused = true
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), f,
		&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}},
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
	// A successful read sets the phase it observes again.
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

// TestDesiredRootHashFromThePoolsImage reads the root hash of each pool's image into its
// Machines' status, and a node that runs another image is not up to date.
func TestDesiredRootHashFromThePoolsImage(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	// A node that runs a config: one without compares nothing (NotObserved).
	n := nodetest.Running(t, secrets, "c", "n1", "sha256:running")
	// The fleet is paused, so no run upgrades n1.
	installFleet(t, ns, tag, secrets, v1.MachineSettings{Address: n.Addr}, true)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.DesiredRootHash != otherRootHash {
				return fmt.Errorf("os %+v", m.Status.OS)
			}
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionFalse, controllers.ReasonImageDrift)
		})
	})
}

// TestNoSecretsStore makes a Machine not ready while the fleet's secrets store is missing.
func TestNoSecretsStore(t *testing.T) {
	ns := namespace(t)
	n := nodetest.Installed(t, nodetest.Secrets(t, "c"), "c", "n1")
	create(t, ns, withStore(fleetObj("f"), "missing"),
		&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}},
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		pool("p", map[string]v1.MachineSettings{"n1": {Address: n.Addr}}),
	)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonNoSecrets)
		})
	})
}
