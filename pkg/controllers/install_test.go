package controllers_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/pki"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

// otherRootHash is the root hash of a pool's image that no test node runs.
var otherRootHash = strings.Repeat("cd", 32)

// installCluster creates in ns the cluster c whose pool p runs the image tag and lists n1 with
// settings, whose secrets are secrets, which is paused when paused, and whose bootstrap clients
// are clients.
func installCluster(t *testing.T, ns, tag string, secrets clustersecrets.Secrets, settings v1.MachineSettings, paused bool, clients ...v1.BootstrapClient) {
	t.Helper()
	c := withStore(&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}, Spec: v1.ClusterSpec{
		Images: map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: tag}}}, Files: ref("sys"), Paused: paused,
		BootstrapClients: clients,
	}}, "site-secrets")
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), c,
		machineConfig("sys", nodetest.SystemDisk+"---\n"+nodetest.Network),
		&v1.MachinePool{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "c"}, ImageName: "img", Machines: map[string]v1.MachineSettings{"n1": settings},
		}},
	)
}

// TestInstallFromMaintenance installs a node that waits in maintenance mode: the controller
// records the fingerprint it trusted first and sends the pool's image by digest. The node does not
// answer while it reboots, and once the installed node answers at the machine's address, the
// Machine runs and its Installed event follows.
func TestInstallFromMaintenance(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, digest := nodetest.Image(t, otherRootHash)
	maint, installs := nodetest.Maintenance(t, secrets)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr}, false)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineInstalling || m.Status.OS == nil || m.Status.OS.Fingerprint != maint.Fingerprint {
				return fmt.Errorf("phase %s, os %+v", m.Status.Phase, m.Status.OS)
			}
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, controllers.ReasonRebooting)
		})
	})
	h := installs.Headers()[0]
	if h.GetSource().GetOci().GetReference() != digest || h.GetInPlace() == nil {
		t.Errorf("install header: source %v, target %v", h.GetSource(), h.GetTarget())
	}
	cert, err := pki.VerifyNode(string(h.GetNodeCertificate()), string(h.GetNodeKey()), secrets.CA.Current.Certificate, time.Now())
	if err != nil || cert.Leaf.Subject.CommonName != "n1" {
		t.Errorf("node certificate: %v", err)
	}
	eventually(t, func() error {
		if err := event(t, ns, "n1", "FingerprintPinned"); err != nil {
			return err
		}
		return event(t, ns, "n1", "InstallSent")
	})

	// The node reboots and does not answer for a while.
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) { p.Spec.Machines["n1"] = v1.MachineSettings{Address: "127.0.0.1:1"} })
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineUnreachable {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, controllers.ReasonRebooting)
		})
	})
	installed := nodetest.Installed(t, secrets, "n1")
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) { p.Spec.Machines["n1"] = v1.MachineSettings{Address: installed.Addr} })
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineRunning || m.Status.OS.RootHash != nodetest.RootHash || m.Status.OS.Fingerprint != maint.Fingerprint {
				return fmt.Errorf("phase %s, os %+v", m.Status.Phase, m.Status.OS)
			}
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionTrue, controllers.ReasonInstalled)
		})
	})
	eventually(t, func() error { return event(t, ns, "n1", "Installed") })
}

// TestPresetFingerprint refuses a node whose certificate is not the one spec.fingerprint names,
// sends it nothing, and installs it once the fingerprint is right.
func TestPresetFingerprint(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	maint, installs := nodetest.Maintenance(t, secrets)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr, Fingerprint: strings.Repeat("00", 32)}, false)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineFailed || (m.Status.OS != nil && m.Status.OS.Fingerprint != "") {
				return fmt.Errorf("phase %s, os %+v", m.Status.Phase, m.Status.OS)
			}
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, node.ReasonFingerprintMismatch)
		})
	})
	if n := len(installs.Headers()); n != 0 {
		t.Fatalf("%d installs sent to a node of another fingerprint", n)
	}
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) {
		p.Spec.Machines["n1"] = v1.MachineSettings{Address: maint.Addr, Fingerprint: "sha256:" + maint.Fingerprint}
	})
	eventually(t, func() error {
		if len(installs.Headers()) == 0 {
			return fmt.Errorf("no install yet")
		}
		return event(t, ns, "n1", "FingerprintVerified")
	})
}

// TestPausedClusterInstallsNothing leaves a node of a paused cluster in maintenance mode.
func TestPausedClusterInstallsNothing(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	maint, installs := nodetest.Maintenance(t, secrets)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr}, true)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineMaintenance {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, controllers.ReasonPaused)
		})
	})
	if n := len(installs.Headers()); n != 0 {
		t.Errorf("%d installs sent while paused", n)
	}
}

// TestAChangedFingerprintIsRecorded records the new fingerprint of a node that booted again in
// maintenance mode, with a warning, and installs it all the same.
func TestAChangedFingerprintIsRecorded(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	maint, installs := nodetest.Maintenance(t, secrets)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr}, false)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.Fingerprint != maint.Fingerprint {
				return fmt.Errorf("os %+v", m.Status.OS)
			}
			return nil
		})
	})
	next := nodetest.Reboot(t, maint)
	sent := len(installs.Headers())
	eventually(t, func() error {
		if err := machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.OS.Fingerprint != next {
				return fmt.Errorf("fingerprint %s, want %s", m.Status.OS.Fingerprint, next)
			}
			return nil
		}); err != nil {
			return err
		}
		if len(installs.Headers()) <= sent {
			return fmt.Errorf("no install after the new fingerprint")
		}
		return event(t, ns, "n1", "FingerprintChanged")
	})
}
