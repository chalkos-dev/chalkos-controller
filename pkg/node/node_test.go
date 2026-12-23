package node_test

import (
	"context"
	"crypto/tls"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/client"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/reason"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"

	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

func admin(t *testing.T, s clustersecrets.Secrets) *tls.Certificate {
	t.Helper()
	cert, err := sdk.AdminCertificate(s, node.ClientName, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// TestObserveReadsTheInstalledNode checks that Observe verifies an installed node with the cluster
// CA and reads its image, its certificate's expiry and when that certificate is due for renewal.
func TestObserveReadsTheInstalledNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, secrets, "n1")
	o, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets))
	if err != nil {
		t.Fatal(err)
	}
	if o.RootHash != nodetest.RootHash || !o.CertificateNotAfter.After(time.Now()) || o.Running != "" ||
		o.CertificateRenewAt.IsZero() || !o.CertificateRenewAt.Before(o.CertificateNotAfter) {
		t.Errorf("observation = %+v", o)
	}
}

// TestObserveAMaintenanceNode checks that a node in maintenance mode returns sdk.ErrNotInstalled,
// and that UnknownCertificate still gives its certificate, which nothing has verified.
func TestObserveAMaintenanceNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n, _ := nodetest.Maintenance(t, secrets)
	_, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets))
	if !errors.Is(err, sdk.ErrNotInstalled) {
		t.Errorf("Observe = %v, want ErrNotInstalled", err)
	}
	if cert, ok := node.UnknownCertificate(err); !ok || cert == nil || pki.Fingerprint(cert.Raw) != n.Fingerprint {
		t.Errorf("UnknownCertificate = %v, %v, want the node's certificate of fingerprint %s", cert, ok, n.Fingerprint)
	}
}

// TestObserveAnotherNode checks that a node installed under another name returns sdk.ErrOtherNode.
func TestObserveAnotherNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, secrets, "n2")
	if _, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets)); !errors.Is(err, sdk.ErrOtherNode) {
		t.Errorf("Observe = %v, want ErrOtherNode", err)
	}
}

// TestObserveANodeOfAnotherCluster checks that a node with a certificate from another cluster's CA
// is refused.
func TestObserveANodeOfAnotherCluster(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, nodetest.Secrets(t, "c"), "n1")
	_, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets))
	if err == nil || errors.Is(err, sdk.ErrNotInstalled) || errors.Is(err, sdk.ErrOtherNode) {
		t.Errorf("Observe = %v, want a verification error", err)
	}
}

// TestObserveReadsTheRunningConfig checks that Observe reads the version of the config the node
// runs.
func TestObserveReadsTheRunningConfig(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Running(t, secrets, "n1", "v1")
	o, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets))
	if err != nil {
		t.Fatal(err)
	}
	if o.Running != "v1" {
		t.Errorf("running config %q, want v1", o.Running)
	}
}

// TestObserveASilentNode checks that Observe gives up when the context ends, if a node accepts the
// connection but never answers.
func TestObserveASilentNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := node.Observe(ctx, nodetest.Silent(t), secrets, "n1", admin(t, secrets))
	if err == nil {
		t.Error("Observe of a node that never answers succeeded")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Observe took %s with a deadline of 200ms", took)
	}
}

// lab returns the cluster c. Its pool p runs the image ref and lists n1 at addr. n1 has the
// documents docs, plus a Registry that allows plain HTTP to ref's registry.
func lab(t *testing.T, ref, addr, docs string) *deliver.Cluster {
	t.Helper()
	docs += "---\n" + nodetest.InsecureRegistry(ref)
	objs := kube.Objects{
		Cluster: v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}, Spec: v1.ClusterSpec{Images: map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: ref}}}}},
		MachinePools: []v1.MachinePool{{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "c"}, ImageName: "img",
			Machines: map[string]v1.MachineSettings{"n1": {Address: addr, Configs: []v1.ConfigRef{{Name: "n1"}}}},
		}}},
		MachineConfigs: []v1.MachineConfig{{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Spec: v1.MachineConfigSpec{Documents: nodetest.Documents(docs)}}},
	}
	fc, err := objs.Build(t.Context(), fleet.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return deliver.NewCluster(fc, nil, nil)
}

// request returns an install of n1 at addr. It trusts the first certificate unless fingerprint is
// set, and Pinned stores the fingerprint in pinned. The test fails if the node gets an install
// before Pinned or Sending was called.
func request(t *testing.T, secrets clustersecrets.Secrets, c *deliver.Cluster, addr, fingerprint string, installs *nodetest.Installs, pinned *string) node.InstallRequest {
	return node.InstallRequest{
		Address: addr, Node: "n1", Cluster: c, Secrets: secrets, Certificate: admin(t, secrets),
		Fingerprint: fingerprint, DialTimeout: 5 * time.Second,
		Pinned: func(_ context.Context, fp string) error {
			if len(installs.Headers()) != 0 {
				t.Error("pinned after the node got the install")
			}
			*pinned = fp
			return nil
		},
		Recheck: func(context.Context) error { return nil },
		Sending: func(context.Context) error {
			if len(installs.Headers()) != 0 {
				t.Error("sending after the node got the install")
			}
			return nil
		},
	}
}

const docs = nodetest.SystemDisk + "---\n" + nodetest.Network

// TestInstallPinsTheFirstFingerprint checks that the first certificate the node presents is trusted
// and reported before anything is sent to the node. The install then has the pool's image by digest
// and n1's config.
func TestInstallPinsTheFirstFingerprint(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, digest := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	var pinned string
	if err := node.Install(t.Context(), request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned)); err != nil {
		t.Fatal(err)
	}
	if pinned != n.Fingerprint {
		t.Errorf("pinned %q, want %q", pinned, n.Fingerprint)
	}
	h := installs.Headers()
	if len(h) != 1 || h[0].GetSource().GetOci().GetReference() != digest || h[0].GetInPlace() == nil || !strings.Contains(h[0].GetConfig(), `"kind":"Network"`) {
		t.Fatalf("installs = %v", h)
	}
	cert, err := pki.VerifyNode(string(h[0].GetNodeCertificate()), string(h[0].GetNodeKey()), secrets.CA.Current.Certificate, time.Now())
	if err != nil || cert.Leaf.Subject.CommonName != "n1" {
		t.Errorf("node certificate: %v, %v", cert, err)
	}
}

// TestInstallTheRunningImageInPlace checks that a node that already runs the pool's image installs
// it without a pull.
func TestInstallTheRunningImageInPlace(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n, installs := nodetest.Maintenance(t, secrets)
	var pinned string
	if err := node.Install(t.Context(), request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned)); err != nil {
		t.Fatal(err)
	}
	h := installs.Headers()
	if len(h) != 1 || h[0].GetSource() != nil || h[0].GetInPlace() == nil {
		t.Fatalf("installs = %v", h)
	}
}

// TestInstallOntoTheInstallersDisk checks that a node that runs the installer installs the pool's
// image, by digest, onto the system disk from the config.
func TestInstallOntoTheInstallersDisk(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, digest := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Installer(t, secrets)
	var pinned string
	if err := node.Install(t.Context(), request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned)); err != nil {
		t.Fatal(err)
	}
	h := installs.Headers()
	if len(h) != 1 || h[0].GetSource().GetOci().GetReference() != digest || h[0].GetDisk().GetSerial() != "chalk-target" {
		t.Fatalf("installs = %v", h)
	}
}

// TestInstallThroughTheNodesMirror checks that the image is read from the mirror in n1's own
// documents, as the node would pull it. The image's reference is in registry.invalid, which does
// not resolve.
func TestInstallThroughTheNodesMirror(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	plain := ocitest.Registry(t)
	pushed := nodetest.Push(t, plain+"/registry.invalid/example/node-metal:v1", strings.Repeat("cd", 32))
	digest := "registry.invalid/example/node-metal@" + pushed[strings.LastIndex(pushed, "@")+1:]
	mirrored := docs + "---\napiVersion: oci.chalkos.dev/v1alpha1\nkind: Mirror\nmetadata: {name: lab}\n" +
		"spec: {registry: registry.invalid, endpoints: [\"http://" + plain + "/v2/registry.invalid\"]}\n" +
		"---\napiVersion: oci.chalkos.dev/v1alpha1\nkind: Registry\nmetadata: {name: mirror}\nspec: {host: \"" + plain + "\", insecure: true}\n"
	n, installs := nodetest.Maintenance(t, secrets)
	var pinned string
	if err := node.Install(t.Context(), request(t, secrets, lab(t, digest, n.Addr, mirrored), n.Addr, "", installs, &pinned)); err != nil {
		t.Fatal(err)
	}
	h := installs.Headers()
	if len(h) != 1 || h[0].GetSource().GetOci().GetReference() != digest {
		t.Fatalf("installs = %v", h)
	}
}

// TestInstallTakesAPresetFingerprint checks that a preset fingerprint is accepted in every form the
// console shows. A different fingerprint is refused before anything is sent to the node.
func TestInstallTakesAPresetFingerprint(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	c := lab(t, tag, n.Addr, docs)
	var pinned string
	err := node.Install(t.Context(), request(t, secrets, c, n.Addr, strings.Repeat("00", 32), installs, &pinned))
	var e *node.Error
	if !errors.As(err, &e) || e.Reason != node.ReasonFingerprintMismatch || !e.Permanent || pinned != "" || len(installs.Headers()) != 0 {
		t.Fatalf("install with another fingerprint = %v, pinned %q, %d installs", err, pinned, len(installs.Headers()))
	}
	if !strings.Contains(e.Error(), n.Fingerprint) {
		t.Errorf("message %q does not name the fingerprint the node presents", e.Error())
	}
	// The handshake fails on the wrong fingerprint, so the node got no call.
	if got := installs.Infos(); got != 0 {
		t.Errorf("the node of another fingerprint got %d Info calls", got)
	}
	if err := node.Install(t.Context(), request(t, secrets, c, n.Addr, "SHA256:"+strings.ToUpper(n.Fingerprint), installs, &pinned)); err != nil {
		t.Fatal(err)
	}
	if len(installs.Headers()) != 1 {
		t.Errorf("%d installs, want 1", len(installs.Headers()))
	}
}

// TestInstallRefusesAnotherBootstrapCA checks that the install fails permanently and sends nothing
// if the image's Bootstrap CA issued none of the controller's client certificates.
func TestInstallRefusesAnotherBootstrapCA(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, nodetest.Secrets(t, "other"))
	var pinned string
	err := node.Install(t.Context(), request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned))
	var e *node.Error
	if !errors.As(err, &e) || e.Reason != node.ReasonBootstrapRefused || !e.Permanent || pinned != "" || len(installs.Headers()) != 0 {
		t.Fatalf("install = %v, pinned %q, %d installs", err, pinned, len(installs.Headers()))
	}
}

// TestBootstrapRefusedNamesTheCAAndTheRemedy checks that the error names the Bootstrap CA the node
// asks for, and says to add one of its clients to spec.bootstrapClients.
func TestBootstrapRefusedNamesTheCAAndTheRemedy(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Bootstrap(t, nodetest.BootstrapCA(t, "acme bootstrap 2037"))
	r := request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, new(string))
	r.BootstrapClients = []node.BootstrapClient{bootstrapClient(t, nodetest.BootstrapCA(t, "acme bootstrap 2027"), "prod-installer")}
	err := node.Install(t.Context(), r)
	var e *node.Error
	if !errors.As(err, &e) || e.Reason != node.ReasonBootstrapRefused {
		t.Fatalf("install = %v", err)
	}
	for _, want := range []string{"acme bootstrap 2037", "spec.bootstrapClients"} {
		if !strings.Contains(e.Message, want) {
			t.Errorf("message %q does not name %q", e.Message, want)
		}
	}
}

// bootstrapClient returns a bootstrap client issued by ca. Its name is also the name of its Secret.
func bootstrapClient(t *testing.T, ca pki.CertKey, name string) node.BootstrapClient {
	t.Helper()
	ck := nodetest.BootstrapClient(t, ca, name, time.Now())
	c, err := node.ParseBootstrapClient(name, []byte(ck.Certificate), []byte(ck.Key), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestInstallPresentsTheBootstrapClient checks that a node whose image has a Bootstrap CA is shown
// the client that CA issued, not the admin certificate, and that Presented reports which client it
// was.
func TestInstallPresentsTheBootstrapClient(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	ca := nodetest.BootstrapCA(t, "acme bootstrap 2027")
	n, installs := nodetest.Bootstrap(t, ca)
	r := request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, new(string))
	r.BootstrapClients = []node.BootstrapClient{
		bootstrapClient(t, nodetest.BootstrapCA(t, "acme bootstrap 2037"), "next-installer"),
		bootstrapClient(t, ca, "prod-installer"),
	}
	var presented []string
	r.Presented = func(c node.BootstrapClient) { presented = append(presented, c.Secret) }
	if err := node.Install(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if len(installs.Headers()) != 1 {
		t.Errorf("%d installs, want 1", len(installs.Headers()))
	}
	if len(presented) != 1 || presented[0] != "prod-installer" {
		t.Errorf("presented %v, want prod-installer once", presented)
	}
}

// TestInstallWithoutABootstrapCAPresentsNoBootstrapClient checks that a node whose image has the
// cluster CA is shown the admin certificate, and that no bootstrap client is reported.
func TestInstallWithoutABootstrapCAPresentsNoBootstrapClient(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	r := request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, new(string))
	r.BootstrapClients = []node.BootstrapClient{bootstrapClient(t, nodetest.BootstrapCA(t, "acme bootstrap 2027"), "prod-installer")}
	r.Presented = func(c node.BootstrapClient) { t.Errorf("presented %s", c.Secret) }
	if err := node.Install(t.Context(), r); err != nil {
		t.Fatal(err)
	}
}

// TestParseBootstrapClient checks that a Secret without a matching certificate and key is refused,
// and so is an expired certificate.
func TestParseBootstrapClient(t *testing.T) {
	ca := nodetest.BootstrapCA(t, "acme bootstrap 2027")
	ck := nodetest.BootstrapClient(t, ca, "prod-installer", time.Now())
	other := nodetest.BootstrapClient(t, ca, "other", time.Now())
	expired := nodetest.BootstrapClient(t, ca, "old-installer", time.Now().Add(-2*time.Hour))
	for _, c := range []struct {
		name, crt, key, reason, says string
	}{
		{"empty", "", "", node.ReasonBootstrapClientInvalid, "prod-installer"},
		{"another key", ck.Certificate, other.Key, node.ReasonBootstrapClientInvalid, "prod-installer"},
		{"expired", expired.Certificate, expired.Key, node.ReasonBootstrapClientExpired, "chalkbuild bootstrap-ca client"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := node.ParseBootstrapClient("prod-installer", []byte(c.crt), []byte(c.key), time.Now())
			var e *node.Error
			if !errors.As(err, &e) || e.Reason != c.reason || !e.Permanent || !strings.Contains(e.Message, c.says) {
				t.Fatalf("parse = %v, want %s naming %q", err, c.reason, c.says)
			}
		})
	}
	got, err := node.ParseBootstrapClient("prod-installer", []byte(ck.Certificate), []byte(ck.Key), time.Now())
	if err != nil || got.Secret != "prod-installer" || len(got.Certificate.Certificate) == 0 {
		t.Fatalf("parse = %+v, %v", got, err)
	}
}

// TestInstallRefusesConfigTheImageRefuses checks that a config the image refuses fails permanently,
// sends nothing, and leaves Secret values out of the message.
func TestInstallRefusesConfigTheImageRefuses(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	refused := nodetest.SystemDisk + "---\napiVersion: chalkos.dev/v1alpha1\nkind: Host\nmetadata: {name: default}\nspec: {hostname: \"Not A Hostname s3cret-value\"}\n---\n" +
		"apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: k}\nspec: {data: {v: s3cret-value}}\n"
	var pinned string
	err := node.Install(t.Context(), request(t, secrets, lab(t, tag, n.Addr, refused), n.Addr, "", installs, &pinned))
	var e *node.Error
	if !errors.As(err, &e) || e.Reason != node.ReasonConfigRefused || !e.Permanent || len(installs.Headers()) != 0 {
		t.Fatalf("install = %v, %d installs", err, len(installs.Headers()))
	}
	if strings.Contains(e.Error(), "s3cret-value") {
		t.Errorf("message %q carries the Secret's value", e.Error())
	}
}

// TestInstallRefusesAPasswordFallback checks that a config whose storage falls back to a password
// is refused, because the controller cannot ask for one.
func TestInstallRefusesAPasswordFallback(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	password := "apiVersion: storage.chalkos.dev/v1alpha1\nkind: SystemDisk\nmetadata: {name: system}\nspec: {disk: {serial: chalk-target}, encryption: {fallback: password}}\n"
	var pinned string
	err := node.Install(t.Context(), request(t, secrets, lab(t, tag, n.Addr, password), n.Addr, "", installs, &pinned))
	var e *node.Error
	if !errors.As(err, &e) || e.Reason != node.ReasonPasswordFallback || !e.Permanent || len(installs.Headers()) != 0 {
		t.Fatalf("install = %v, %d installs", err, len(installs.Headers()))
	}
}

// TestInstallStopsWhenTheStoreMovedOn checks that nothing is sent when Recheck refuses.
func TestInstallStopsWhenTheStoreMovedOn(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	var pinned string
	r := request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned)
	r.Recheck = func(context.Context) error { return errors.New("the secrets store moved on") }
	r.Sending = func(context.Context) error {
		t.Error("sending an install the recheck refused")
		return nil
	}
	err := node.Install(t.Context(), r)
	var e *node.Error
	if !errors.As(err, &e) || e.Reason != node.ReasonStoreChanged || e.Permanent || len(installs.Headers()) != 0 {
		t.Fatalf("install = %v, %d installs", err, len(installs.Headers()))
	}
}

// TestInstallUnreachable checks that an unreachable node is not a permanent error.
func TestInstallUnreachable(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	var pinned string
	err := node.Install(t.Context(), request(t, secrets, lab(t, tag, "127.0.0.1:1", nodetest.SystemDisk), "127.0.0.1:1", "", &nodetest.Installs{}, &pinned))
	var e *node.Error
	if !errors.As(err, &e) || e.Reason != node.ReasonUnreachable || e.Permanent {
		t.Fatalf("install = %v", err)
	}
}

// TestInstallTakesInstalledAndRebootsAsSuccess checks that the install succeeds when the node
// answers that it is installed and reboots. A node gives that answer if it got the same install a
// moment earlier.
func TestInstallTakesInstalledAndRebootsAsSuccess(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	detail, err := client.NewReasonDetail(reason.InstalledAndReboots, nil)
	if err != nil {
		t.Fatal(err)
	}
	installs.AnswerWith(connect.NewError(connect.CodeFailedPrecondition, "the node is installed and reboots").WithDetail(detail))
	var pinned string
	if err := node.Install(t.Context(), request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned)); err != nil {
		t.Fatalf("install = %v, want success", err)
	}
}

// TestInstallANodeThatTurnsNormal checks that the error is not permanent when the node answers in
// normal mode on the pinned connection. This happens if it reboots into an install between the two
// connections.
func TestInstallANodeThatTurnsNormal(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	installs.NormalModeAfter(1)
	var pinned string
	err := node.Install(t.Context(), request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned))
	var e *node.Error
	if !errors.As(err, &e) || e.Reason != node.ReasonNormalMode || e.Permanent || pinned != "" || len(installs.Headers()) != 0 {
		t.Fatalf("install = %v, pinned %q, %d installs", err, pinned, len(installs.Headers()))
	}
}

// TestInstallStopsWhenPinnedFails checks that nothing is sent when Pinned fails, and that its error
// is returned unchanged.
func TestInstallStopsWhenPinnedFails(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	var pinned string
	r := request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned)
	failed := errors.New("the API server refused the status")
	r.Pinned = func(context.Context, string) error { return failed }
	if err := node.Install(t.Context(), r); err != failed || len(installs.Headers()) != 0 {
		t.Fatalf("install = %v, %d installs", err, len(installs.Headers()))
	}
}

// TestInstallStopsWhenSendingFails checks that nothing is sent when Sending fails, and that its
// error is returned unchanged.
func TestInstallStopsWhenSendingFails(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, strings.Repeat("cd", 32))
	n, installs := nodetest.Maintenance(t, secrets)
	var pinned string
	r := request(t, secrets, lab(t, tag, n.Addr, docs), n.Addr, "", installs, &pinned)
	failed := errors.New("the API server refused the finalizer")
	r.Sending = func(context.Context) error { return failed }
	if err := node.Install(t.Context(), r); err != failed || len(installs.Headers()) != 0 {
		t.Fatalf("install = %v, %d installs", err, len(installs.Headers()))
	}
}

// TestObserveABootstrapNode checks that UnknownCertificate recognises a node in maintenance mode
// whose image has a Bootstrap CA. Such a node refuses the admin certificate.
func TestObserveABootstrapNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n, _ := nodetest.Bootstrap(t, nodetest.BootstrapCA(t, "acme bootstrap 2027"))
	_, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets))
	cert, ok := node.UnknownCertificate(err)
	if err == nil || errors.Is(err, sdk.ErrNotInstalled) || !ok {
		t.Fatalf("Observe = %v, want UnknownCertificate", err)
	}
	if cert == nil || pki.Fingerprint(cert.Raw) != n.Fingerprint {
		t.Errorf("UnknownCertificate gives %v, want the node's certificate of fingerprint %s", cert, n.Fingerprint)
	}
}
