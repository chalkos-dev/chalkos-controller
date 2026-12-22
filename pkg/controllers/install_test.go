package controllers_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"
	"github.com/chalkos-dev/chalkos/pkg/pki"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// otherRootHash is the root hash of an image that no test node runs.
var otherRootHash = strings.Repeat("cd", 32)

// installCluster creates the cluster c in ns with the pool p, which runs the image tag and lists n1
// with settings.
func installCluster(t *testing.T, ns, tag string, secrets clustersecrets.Secrets, settings v1.MachineSettings, paused bool, clients ...v1.BootstrapClient) {
	t.Helper()
	c := withStore(&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}, Spec: v1.ClusterSpec{
		Images: map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: tag}}}, Configs: ref("sys"), Paused: paused,
		BootstrapClients: clients,
	}}, "site-secrets")
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), c,
		machineConfig("sys", restingDocs(tag)),
		&v1.MachinePool{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "c"}, ImageName: "img", Machines: map[string]v1.MachineSettings{"n1": settings},
		}},
	)
}

// TestInstallFromMaintenance: the controller installs a node that waits in maintenance mode. It
// records the fingerprint, which it trusts on first use, and sends the pool's image by digest. The
// node does not answer while it reboots. Once it answers as an installed node, the Machine is
// Running and gets an Installed event.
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

// TestPresetFingerprint: if a node's certificate does not match spec.fingerprint, nothing is sent
// to it. Once the fingerprint is corrected, the node is installed.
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

// TestPausedClusterInstallsNothing: a node of a paused cluster stays in maintenance mode.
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

// TestAChangedFingerprintIsRecorded: if a node in maintenance mode has rebooted and has a new
// fingerprint, the controller records it with a warning and still installs the node.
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

// TestDeletingAMachineAfterItsInstallRetiresItsName: a Machine is deleted after its install was
// sent, but before the node answered as installed, for example while it reboots. The install gave
// the node a certificate for its name. The Machine therefore has the remove finalizer as soon as
// the install is sent, and waits until the name is retired. No remove phase runs, because the node
// never ran in the cluster.
func TestDeletingAMachineAfterItsInstallRetiresItsName(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n1 := nodetest.Delivered(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n1.Addr}, false)
	maint, _ := nodetest.Maintenance(t, secrets)
	// A hand-written Machine of the pool. The pool does not list it.
	create(t, ns, machineOf("w3", "p", v1.MachineSettings{Address: maint.Addr}))
	eventually(t, func() error { return event(t, ns, "w3", "InstallSent") })
	eventually(t, finalized(t, ns, "w3"))
	// The node reboots and does not answer.
	update(t, ns, "w3", &v1.Machine{}, func(m *v1.Machine) { m.Spec.Address = "127.0.0.1:1" })
	eventually(t, func() error {
		return machine(t, ns, "w3", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineUnreachable {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, controllers.ReasonRebooting)
		})
	})
	if err := k8sClient.Delete(t.Context(), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "w3", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, phaseOf(t, ns, "w3-remove", v1.OperationSucceeded, ops.ReasonSucceeded))
	var o v1.Operation
	if err := get(t, ns, "w3-remove", &o); err != nil {
		t.Fatal(err)
	}
	if o.Spec.Remove != nil || o.Spec.Revoke == nil || o.Spec.Revoke.Name != "w3" || !o.Spec.Revoke.Retire {
		t.Errorf("the Operation's spec: %+v", o.Spec)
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

// TestDeletingAMachineWhoseInstallStoppedLetsItGo: an install stopped after the fingerprint was
// pinned but before anything was sent, here because the image cannot be read. The node received
// nothing, so the Machine has no finalizer, disappears immediately when deleted, and its name is
// not retired.
func TestDeletingAMachineWhoseInstallStoppedLetsItGo(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	maint, installs := nodetest.Maintenance(t, secrets)
	create(t, ns,
		storeSecret(t, "site-secrets", secrets), withStore(clusterObj("c"), "site-secrets"),
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		pool("p", map[string]v1.MachineSettings{"n2": {}}),
		machineOf("w3", "p", v1.MachineSettings{Address: maint.Addr}),
	)
	eventually(t, func() error {
		return machine(t, ns, "w3", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.Fingerprint != maint.Fingerprint {
				return fmt.Errorf("os %+v", m.Status.OS)
			}
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, node.ReasonImageUnreadable)
		})
	})
	var m v1.Machine
	if err := get(t, ns, "w3", &m); err != nil || len(m.Finalizers) != 0 || len(installs.Headers()) != 0 {
		t.Fatalf("finalizers %v, %d installs: %v", m.Finalizers, len(installs.Headers()), err)
	}
	if err := k8sClient.Delete(t.Context(), &m); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		if err := get(t, ns, "w3", &v1.Machine{}); !apierrors.IsNotFound(err) {
			return fmt.Errorf("the Machine stays: %v", err)
		}
		return nil
	})
	if err := get(t, ns, "w3-remove", &v1.Operation{}); !apierrors.IsNotFound(err) {
		t.Errorf("a remove Operation exists: %v", err)
	}
	if storeOf(t, ns).IsRetired("w3") {
		t.Error("w3 is retired")
	}
}

// TestHoldForRemovalBindsTheMachine: only the Machine the install was prepared for gets the remove
// finalizer. If it was replaced by another of the same name or is being deleted, the install stops
// and no finalizer is set.
func TestHoldForRemovalBindsTheMachine(t *testing.T) {
	ns := namespace(t)
	// These Machines have no address, so the reconciler writes their status once and does not touch
	// them again.
	read := func(name string) *v1.Machine {
		t.Helper()
		var m v1.Machine
		eventually(t, func() error {
			if err := get(t, ns, name, &m); err != nil {
				return err
			}
			return condition(m.Status.Conditions, v1.ConditionAddressKnown, metav1.ConditionFalse, controllers.ReasonNoAddress)
		})
		return &m
	}
	create(t, ns, machineOf("w3", "p", v1.MachineSettings{}), machineOf("w4", "p", v1.MachineSettings{}))
	if err := controllers.HoldForRemoval(t.Context(), k8sClient, read("w3")); err != nil {
		t.Fatal(err)
	}
	eventually(t, finalized(t, ns, "w3"))

	earlier := read("w4")
	if err := k8sClient.Delete(t.Context(), earlier); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		if err := get(t, ns, "w4", &v1.Machine{}); !apierrors.IsNotFound(err) {
			return fmt.Errorf("w4 stays: %v", err)
		}
		return nil
	})
	create(t, ns, machineOf("w4", "p", v1.MachineSettings{}))
	later := read("w4")
	if err := controllers.HoldForRemoval(t.Context(), k8sClient, earlier); err == nil || !strings.Contains(err.Error(), "was replaced") {
		t.Fatalf("hold the replaced w4: %v", err)
	}

	const held = "test.chalkos.dev/held"
	update(t, ns, "w4", &v1.Machine{}, func(m *v1.Machine) { controllerutil.AddFinalizer(m, held) })
	if err := k8sClient.Delete(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	if err := controllers.HoldForRemoval(t.Context(), k8sClient, later); err == nil || !strings.Contains(err.Error(), "was deleted") {
		t.Fatalf("hold the deleted w4: %v", err)
	}
	var m v1.Machine
	if err := get(t, ns, "w4", &m); err != nil || controllerutil.ContainsFinalizer(&m, controllers.FinalizerRemove) {
		t.Fatalf("w4's finalizers %v: %v", m.Finalizers, err)
	}
	update(t, ns, "w4", &v1.Machine{}, func(m *v1.Machine) { controllerutil.RemoveFinalizer(m, held) })
}

// TestInstallFromAnIndex installs an arm64 Machine with the arm64 image of the index its tag names.
func TestInstallFromAnIndex(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag := ocitest.Registry(t) + "/lab/test-metal:v1"
	_, images := nodetest.PushIndex(t, tag, map[string]string{"x86-64": strings.Repeat("12", 32), "arm64": otherRootHash})
	maint, installs := nodetest.Maintenance(t, secrets)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr, Architecture: "arm64"}, false)
	eventually(t, func() error {
		if len(installs.Headers()) == 0 {
			return errors.New("nothing was installed")
		}
		return nil
	})
	if got := installs.Headers()[0].GetSource().GetOci().GetReference(); got != images["arm64"] {
		t.Errorf("installed %s, want %s", got, images["arm64"])
	}
}

// TestInstallWithoutTheArchitecture installs nothing on a Machine whose architecture the index lacks.
// If it is the first Machine by name, the image is not pinned and the Cluster says so. Otherwise the
// Machine does.
func TestInstallWithoutTheArchitecture(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag := ocitest.Registry(t) + "/lab/test-metal:v1"
	nodetest.PushIndex(t, tag, map[string]string{"x86-64": otherRootHash})
	maint, installs := nodetest.Maintenance(t, secrets)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr, Architecture: "arm64"}, false)
	eventually(t, func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		if err := condition(c.Status.Conditions, controllers.ConditionImagesPinned, metav1.ConditionFalse, controllers.ReasonImagesUnread); err != nil {
			return err
		}
		if cond := meta.FindStatusCondition(c.Status.Conditions, controllers.ConditionImagesPinned); !strings.Contains(cond.Message, "arm64") {
			return fmt.Errorf("ImagesPinned = %q, want the missing architecture", cond.Message)
		}
		return nil
	})
	// With n0, which the index covers, the image is pinned.
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) { p.Spec.Machines["n0"] = v1.MachineSettings{} })
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if err := condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, node.ReasonImageUnreadable); err != nil {
				return err
			}
			if c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionInstalled); !strings.Contains(c.Message, "arm64") {
				return fmt.Errorf("Installed = %q, want the missing architecture", c.Message)
			}
			return nil
		})
	})
	if n := len(installs.Headers()); n != 0 {
		t.Errorf("%d installs sent", n)
	}
}
