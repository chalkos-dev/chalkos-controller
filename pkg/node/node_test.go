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

// TestObserveReadsTheInstalledNode reads the image an installed node runs, its certificate's
// expiry and when it is due for renewal, verified by the cluster CA.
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

// TestObserveAMaintenanceNode tells a node in maintenance mode by sdk.ErrNotInstalled.
func TestObserveAMaintenanceNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n, _ := nodetest.Maintenance(t, secrets)
	if _, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets)); !errors.Is(err, sdk.ErrNotInstalled) {
		t.Errorf("Observe = %v, want ErrNotInstalled", err)
	}
}

// TestObserveAnotherNode tells a node installed under another name by sdk.ErrOtherNode.
func TestObserveAnotherNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, secrets, "n2")
	if _, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets)); !errors.Is(err, sdk.ErrOtherNode) {
		t.Errorf("Observe = %v, want ErrOtherNode", err)
	}
}

// TestObserveANodeOfAnotherCluster refuses a node whose certificate another cluster's CA issued.
func TestObserveANodeOfAnotherCluster(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, nodetest.Secrets(t, "c"), "n1")
	_, err := node.Observe(t.Context(), n.Addr, secrets, "n1", admin(t, secrets))
	if err == nil || errors.Is(err, sdk.ErrNotInstalled) || errors.Is(err, sdk.ErrOtherNode) {
		t.Errorf("Observe = %v, want a verification error", err)
	}
}

// TestObserveReadsTheRunningConfig reads the version of the config the node runs.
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

// TestObserveASilentNode gives up on a node that accepts the connection and never answers once
// the context ends.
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

// lab is the cluster c, whose pool p runs the image ref and lists n1 at addr, with n1's own
// documents docs and a Registry that lets ref's registry serve plain HTTP.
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

// request is an install of n1 at addr, pinned on first use unless fingerprint is set, whose
// Pinned records the fingerprint, and which fails the test when the node got an install before
// Pinned or Sending.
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

// TestInstallPinsTheFirstFingerprint trusts the certificate the node presents first, says so
// before the node gets anything, and sends the pool's image by digest and n1's config.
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

// TestInstallTheRunningImageInPlace installs a node that runs the pool's image already with that
// image, without a pull.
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

// TestInstallOntoTheInstallersDisk installs the pool's image by digest onto the system disk the
// config names, from a node that runs the installer.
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

// TestInstallThroughTheNodesMirror installs an image named by its canonical reference in
// registry.invalid, which does not resolve, from the mirror n1's own documents name, as the node
// would pull it.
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

// TestInstallTakesAPresetFingerprint installs a node whose fingerprint the operator wrote down in
// any form the console shows, and refuses another before the node gets anything.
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
	// The connection pinned to another fingerprint fails at the handshake: the node got no call.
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

// TestInstallRefusesAnotherBootstrapCA refuses for good a node whose image's Bootstrap CA issued
// none of the controller's client certificates, and sends nothing.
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

// TestBootstrapRefusedNamesTheCAAndTheRemedy names the Bootstrap CA the node asks for, and says
// to add a client of it to spec.bootstrapClients.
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

// bootstrapClient is a bootstrap client of ca, of the name, held in the Secret of that name.
func bootstrapClient(t *testing.T, ca pki.CertKey, name string) node.BootstrapClient {
	t.Helper()
	ck := nodetest.BootstrapClient(t, ca, name, time.Now())
	c, err := node.ParseBootstrapClient(name, []byte(ck.Certificate), []byte(ck.Key), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestInstallPresentsTheBootstrapClient presents to a node whose image carries a Bootstrap CA the
// bootstrap client that CA issued, ahead of the admin certificate, and says which one it was.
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

// TestInstallWithoutABootstrapCAPresentsNoBootstrapClient presents the admin certificate to a
// node whose image carries the cluster CA, and reports no bootstrap client.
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

// TestParseBootstrapClient refuses a Secret that holds no certificate and key of one pair, and a
// certificate that expired.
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

// TestInstallRefusesConfigTheImageRefuses refuses for good a config its image refuses, without a
// Secret's value in the message, and sends nothing.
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

// TestInstallRefusesAPasswordFallback refuses a config whose storage falls back to a password,
// which the controller cannot ask for.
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

// TestInstallStopsWhenTheStoreMovedOn sends nothing when the recheck refuses.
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

// TestInstallUnreachable is a passing failure.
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

// TestInstallTakesInstalledAndRebootsAsSuccess takes the node's answer that it installed and
// reboots, as a node that got the same install a moment earlier gives, for an install.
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

// TestInstallANodeThatTurnsNormal is a passing failure when the node answers in normal mode on
// the pinned connection, as one that rebooted into an install between the two dials does.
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

// TestInstallStopsWhenPinnedFails sends nothing when recording the fingerprint fails, and returns
// that error as it is.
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

// TestInstallStopsWhenSendingFails sends nothing when Sending fails, and returns that error as
// it is.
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

// TestObserveABootstrapNode tells a node in maintenance mode whose image carries a Bootstrap CA,
// which refuses the admin certificate, by UnknownCertificate.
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
