package controllers_test

import (
	"fmt"
	"slices"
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

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

// tlsSecret is a kubernetes.io/tls Secret of the name that holds ck, as kubectl create secret
// tls writes it.
func tlsSecret(name string, ck pki.CertKey) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name}, Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{corev1.TLSCertKey: []byte(ck.Certificate), corev1.TLSPrivateKeyKey: []byte(ck.Key)}}
}

// secretRef is a bootstrap client of the Secret of the name.
func secretRef(name string) v1.BootstrapClient {
	return v1.BootstrapClient{SecretRef: &v1.LocalRef{Name: name}}
}

// installedWith checks that n1's install failed with reason and a message that holds each of says.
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

// eventSays checks that the object of ns has an event of the reason whose note holds says.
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

// TestInstallWithABootstrapClient installs a node whose image carries a Bootstrap CA of its own
// with the client of that CA from the Cluster's spec.bootstrapClients, ignores the entries that
// name files, and records which Secret the node accepted.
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
		v1.BootstrapClient{File: &v1.BootstrapClientFile{Path: "bootstrap/prod-installer.pem"}},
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

// TestBootstrapRefusedUntilTheSecretChanges reports a node whose Bootstrap CA issued none of the
// bootstrap clients, naming the CA it asks for, and installs it once the Secret holds a client of
// that CA.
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

// TestInvalidBootstrapClients reports a Secret of spec.bootstrapClients that is missing, holds no
// key pair, or holds a certificate that expired, and sends the node nothing.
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

// TestASecretWakesTheInstallsWaitingOnIt maps a change of a Secret to the Machines of the
// Clusters whose spec.bootstrapClients name it, and whose install waits on a bootstrap client.
func TestASecretWakesTheInstallsWaitingOnIt(t *testing.T) {
	ns := namespace(t)
	paused := func(name string, clients ...v1.BootstrapClient) *v1.Cluster {
		c := clusterObj(name)
		c.Spec.Paused, c.Spec.BootstrapClients = true, clients
		return c
	}
	create(t, ns,
		paused("c", secretRef("prod-installer")), paused("d", secretRef("other")),
		machineOf("refused", "p", v1.MachineSettings{}), machineOf("invalid", "p", v1.MachineSettings{}),
		machineOf("installed", "p", v1.MachineSettings{}),
	)
	other := machineOf("elsewhere", "p", v1.MachineSettings{})
	other.Spec.ClusterRef.Name = "d"
	create(t, ns, other)
	for name, reason := range map[string]string{"refused": node.ReasonBootstrapRefused, "invalid": node.ReasonBootstrapClientInvalid,
		"installed": controllers.ReasonInstalled, "elsewhere": node.ReasonBootstrapRefused} {
		eventually(t, func() error {
			var m v1.Machine
			if err := get(t, ns, name, &m); err != nil {
				return err
			}
			meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: v1.ConditionInstalled, Status: metav1.ConditionFalse, Reason: reason, Message: "-"})
			return k8sClient.Status().Update(t.Context(), &m)
		})
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "prod-installer", Namespace: ns}}
	eventually(t, func() error {
		var got []string
		for _, r := range controllers.WaitingOnBootstrapClients(t.Context(), k8sClient, secret) {
			got = append(got, r.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, []string{"invalid", "refused"}) {
			return fmt.Errorf("requests %v, want invalid and refused", got)
		}
		return nil
	})
}
