package controllers_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/sdk/sdktest"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

// tlsSecret returns a kubernetes.io/tls Secret with ck, like kubectl create secret tls does.
func tlsSecret(name string, ck pki.CertKey) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name}, Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{corev1.TLSCertKey: []byte(ck.Certificate), corev1.TLSPrivateKeyKey: []byte(ck.Key)}}
}

// secretRef returns a bootstrap client that refers to the Secret name.
func secretRef(name string) v1.BootstrapClient {
	return v1.BootstrapClient{SecretRef: &v1.LocalRef{Name: name}}
}

// installedWith checks that n1's install failed with reason and a message that contains every
// string in says.
func installedWith(t *testing.T, ns, reason string, says ...string) error {
	return machine(t, ns, "n1", func(m *v1.Machine) error {
		if err := condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, reason); err != nil {
			return err
		}
		msg := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionInstalled).Message
		for _, s := range says {
			if !strings.Contains(msg, s) {
				return fmt.Errorf("Installed message %q does not say %q", msg, s)
			}
		}
		return nil
	})
}

// eventSays checks that the object regarding in ns has an event with the reason and a note that
// contains says.
func eventSays(t *testing.T, ns, regarding, reason, says string) error {
	var list eventsv1.EventList
	if err := k8sClient.List(t.Context(), &list, client.InNamespace(ns)); err != nil {
		return err
	}
	for _, e := range list.Items {
		if e.Regarding.Name == regarding && e.Reason == reason && strings.Contains(e.Note, says) {
			return nil
		}
	}
	return fmt.Errorf("no event %s of %s that says %q", reason, regarding, says)
}

// TestInstallWithABootstrapClient: a node whose image has its own Bootstrap CA can be installed
// with a client of that CA from spec.bootstrapClients. An event records which Secret the node
// accepted.
func TestInstallWithABootstrapClient(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	ca := nodetest.BootstrapCA(t, "acme bootstrap 2027")
	maint, installs := nodetest.Bootstrap(t, ca)
	create(t, ns,
		tlsSecret("next-installer", nodetest.BootstrapClient(t, nodetest.BootstrapCA(t, "acme bootstrap 2037"), "next-installer", time.Now())),
		tlsSecret("prod-installer", nodetest.BootstrapClient(t, ca, "prod-installer", time.Now())))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr}, false,
		secretRef("next-installer"), secretRef("prod-installer"))
	eventually(t, func() error {
		if len(installs.Headers()) == 0 {
			return fmt.Errorf("no install yet")
		}
		return eventSays(t, ns, "n1", "BootstrapClientAccepted", "prod-installer")
	})
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, controllers.ReasonRebooting)
		})
	})
}

// TestBootstrapRefusedUntilTheSecretChanges: if none of the bootstrap clients was issued by the
// node's Bootstrap CA, the error names the CA the node asks for. Secrets are not watched, so once
// the Secret has a client of that CA, the node is installed at the next observe interval.
func TestBootstrapRefusedUntilTheSecretChanges(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	ca := nodetest.BootstrapCA(t, "acme bootstrap 2037")
	maint, installs := nodetest.Bootstrap(t, ca)
	create(t, ns, tlsSecret("prod-installer", nodetest.BootstrapClient(t, nodetest.BootstrapCA(t, "acme bootstrap 2027"), "prod-installer", time.Now())))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr}, false, secretRef("prod-installer"))
	eventually(t, func() error {
		return installedWith(t, ns, node.ReasonBootstrapRefused, "acme bootstrap 2037", "spec.bootstrapClients")
	})
	if n := len(installs.Headers()); n != 0 {
		t.Fatalf("%d installs sent to a node that refused the controller", n)
	}
	fresh := tlsSecret("prod-installer", nodetest.BootstrapClient(t, ca, "prod-installer", time.Now()))
	update(t, ns, "prod-installer", &corev1.Secret{}, func(s *corev1.Secret) { s.Data = fresh.Data })
	eventually(t, func() error {
		if len(installs.Headers()) == 0 {
			return fmt.Errorf("no install yet")
		}
		return nil
	})
}

// TestInvalidBootstrapClients: a Secret in spec.bootstrapClients that is missing, has no key pair
// or has an expired certificate is reported, and nothing is sent to the node.
func TestInvalidBootstrapClients(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	ca := nodetest.BootstrapCA(t, "acme bootstrap 2027")
	maint, installs := nodetest.Bootstrap(t, ca)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr}, false, secretRef("prod-installer"))
	eventually(t, func() error {
		return installedWith(t, ns, node.ReasonBootstrapClientInvalid, "prod-installer", "does not exist")
	})
	create(t, ns, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "prod-installer"}, Data: map[string][]byte{corev1.TLSCertKey: []byte("no PEM")}})
	eventually(t, func() error {
		return installedWith(t, ns, node.ReasonBootstrapClientInvalid, "prod-installer", "tls.crt")
	})
	old := tlsSecret("", nodetest.BootstrapClient(t, ca, "prod-installer", time.Now().Add(-2*time.Hour)))
	update(t, ns, "prod-installer", &corev1.Secret{}, func(s *corev1.Secret) { s.Data = old.Data })
	eventually(t, func() error {
		return installedWith(t, ns, node.ReasonBootstrapClientExpired, "prod-installer", "chalkbuild bootstrap-ca client")
	})
	if n := len(installs.Headers()); n != 0 {
		t.Fatalf("%d installs sent with an invalid bootstrap client", n)
	}
	eventually(t, func() error { return event(t, ns, "n1", "InstallFailed") })
}

// bootstrapAfter sets up the Machine n1 for a node in maintenance mode whose image has its own
// Bootstrap CA, together with a bootstrap client of that CA. The Cluster stays paused, so that
// nothing is installed, until change has been applied to n1's status.
func bootstrapAfter(t *testing.T, ns string, change func(*v1.MachineOS)) (sdktest.Node, *nodetest.Installs) {
	t.Helper()
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	ca := nodetest.BootstrapCA(t, "acme bootstrap 2027")
	maint, installs := nodetest.Bootstrap(t, ca)
	create(t, ns, tlsSecret("prod-installer", nodetest.BootstrapClient(t, ca, "prod-installer", time.Now())))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr}, true, secretRef("prod-installer"))
	unpauseAfter(t, ns, change)
	return maint, installs
}

// unpauseAfter waits until the paused Cluster c holds back the install of n1, applies change to
// n1's status and unpauses the Cluster.
func unpauseAfter(t *testing.T, ns string, change func(*v1.MachineOS)) {
	t.Helper()
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionInstalled, metav1.ConditionFalse, controllers.ReasonPaused)
		})
	})
	eventually(t, func() error {
		var m v1.Machine
		if err := get(t, ns, "n1", &m); err != nil {
			return err
		}
		if m.Status.OS == nil {
			m.Status.OS = &v1.MachineOS{}
		}
		change(m.Status.OS)
		return k8sClient.Status().Update(t.Context(), &m)
	})
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.Paused = false })
}

// TestAnUnknownCertificateAtAnInstalledMachine: if the address of an installed Machine answers with
// a certificate that the cluster CAs did not issue, no install is sent. The condition shows the
// certificate's issuer and fingerprint. Once spec.fingerprint is set to that fingerprint, the node
// is installed.
func TestAnUnknownCertificateAtAnInstalledMachine(t *testing.T) {
	ns := namespace(t)
	maint, installs := bootstrapAfter(t, ns, func(os *v1.MachineOS) { os.RootHash = otherRootHash })
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineUnreachable {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			if err := condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonUnknownIdentity); err != nil {
				return err
			}
			msg := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionReady).Message
			for _, s := range []string{"chalkd", maint.Fingerprint, "spec.fingerprint"} {
				if !strings.Contains(msg, s) {
					return fmt.Errorf("Ready message %q does not say %q", msg, s)
				}
			}
			return nil
		})
	})
	if n := len(installs.Headers()); n != 0 {
		t.Fatalf("%d installs sent to an unknown certificate at an installed machine", n)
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

// TestAMaintenanceClaimAtAnInstalledMachine: a server at the address of an installed Machine gets no
// install either if it says that it is in maintenance mode, because nothing verifies that answer.
// Once spec.fingerprint is set to its fingerprint, it is installed.
func TestAMaintenanceClaimAtAnInstalledMachine(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, otherRootHash)
	maint, installs := nodetest.Maintenance(t, secrets)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: maint.Addr}, true)
	recorded := strings.Repeat("00", 32)
	unpauseAfter(t, ns, func(os *v1.MachineOS) { os.RootHash, os.Fingerprint = otherRootHash, recorded })
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Phase != v1.MachineUnreachable {
				return fmt.Errorf("phase %s", m.Status.Phase)
			}
			if err := condition(m.Status.Conditions, v1.ConditionReady, metav1.ConditionFalse, controllers.ReasonUnknownIdentity); err != nil {
				return err
			}
			if msg := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionReady).Message; !strings.Contains(msg, maint.Fingerprint) {
				return fmt.Errorf("Ready message %q does not name the fingerprint %s", msg, maint.Fingerprint)
			}
			if m.Status.OS.Fingerprint != recorded {
				return fmt.Errorf("the server's fingerprint %s replaced the recorded one", m.Status.OS.Fingerprint)
			}
			return nil
		})
	})
	if n := len(installs.Headers()); n != 0 {
		t.Fatalf("%d installs sent to a server that only says it is in maintenance mode", n)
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

// TestAnUnknownCertificateAtANewMachine: a node with a certificate that the cluster CAs did not
// issue is installed if its Machine never ran as an installed node, even if an earlier attempt
// recorded a fingerprint.
func TestAnUnknownCertificateAtANewMachine(t *testing.T) {
	ns := namespace(t)
	_, installs := bootstrapAfter(t, ns, func(os *v1.MachineOS) { os.Fingerprint = strings.Repeat("00", 32) })
	eventually(t, func() error {
		if len(installs.Headers()) == 0 {
			return fmt.Errorf("no install yet")
		}
		return event(t, ns, "n1", "FingerprintChanged")
	})
}
