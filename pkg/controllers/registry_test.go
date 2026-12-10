package controllers_test

import (
	"fmt"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

// TestAClusterReadsItsImageFromTheClusterRegistry has a Cluster whose image is reachable only
// through a TLS mirror that serves a certificate of the Cluster's CA and reads for a client
// certificate of it, as the chalkos-k8s cluster registry does. The Cluster names the image by its
// canonical reference in registry.invalid, which does not resolve. Its Machine carries the image's
// root hash, and the mirror saw the controller's admin certificate.
func TestAClusterReadsItsImageFromTheClusterRegistry(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	plain := ocitest.Registry(t)
	pushed := nodetest.Push(t, plain+"/registry.invalid/example/node-metal:v1", otherRootHash)
	canonical := "registry.invalid/example/node-metal@" + digestOf(pushed)
	mirror, _, clients := ocitest.TLSRegistry(t, secrets.CA.Current.CertKey(), plain)
	docs := nodetest.SystemDisk + "---\n" + nodetest.Network + "---\n" + fmt.Sprintf(`apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: cluster-registry}
spec: {registry: registry.invalid, endpoints: ["https://%[1]s/v2/registry.invalid"]}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: cluster-registry}
spec: {host: "%[1]s", ca: cluster, clientCertificate: cluster}
`, mirror)
	// A node that runs a config, so its Machine compares images; the cluster is paused, so no run
	// upgrades it.
	n := nodetest.Running(t, secrets, "n1", "sha256:running")
	create(t, ns,
		storeSecret(t, "site-secrets", secrets),
		withStore(&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}, Spec: v1.ClusterSpec{
			Images: map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: canonical}}}, Configs: ref("sys"), Paused: true,
		}}, "site-secrets"),
		machineConfig("sys", docs),
		&v1.MachinePool{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "c"}, ImageName: "img", Machines: map[string]v1.MachineSettings{"n1": {Address: n.Addr}},
		}},
	)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.DesiredRootHash != otherRootHash {
				return fmt.Errorf("os %+v, conditions %+v", m.Status.OS, m.Status.Conditions)
			}
			return nil
		})
	})
	if _, ok := clients.Load(node.ClientName); !ok {
		var seen []string
		clients.Range(func(k, _ any) bool { seen = append(seen, k.(string)); return true })
		t.Errorf("the mirror saw the clients %s, want %s", strings.Join(seen, ", "), node.ClientName)
	}
}

// TestAClusterPinsATagThroughTheClusterRegistry has a Cluster that names its image by a tag that
// only a TLS mirror serves, which reads for a client certificate of the Cluster's CA. The
// registry the tag names does not resolve, so the tag resolves through the node's Mirror and
// Registry documents alone, and status.images pins the digest the mirror gives.
func TestAClusterPinsATagThroughTheClusterRegistry(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	plain := ocitest.Registry(t)
	tag := "registry.invalid/example/node-metal:v1"
	digest := digestOf(nodetest.Push(t, plain+"/"+tag, otherRootHash))
	mirror, _, _ := ocitest.TLSRegistry(t, secrets.CA.Current.CertKey(), plain)
	docs := nodetest.SystemDisk + "---\n" + nodetest.Network + "---\n" + fmt.Sprintf(`apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: cluster-registry}
spec: {registry: registry.invalid, endpoints: ["https://%[1]s/v2/registry.invalid"]}
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: cluster-registry}
spec: {host: "%[1]s", ca: cluster, clientCertificate: cluster}
`, mirror)
	create(t, ns,
		storeSecret(t, "site-secrets", secrets),
		withStore(&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}, Spec: v1.ClusterSpec{
			Images: map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: tag}}}, Configs: ref("sys"), Paused: true,
		}}, "site-secrets"),
		machineConfig("sys", docs),
		&v1.MachinePool{ObjectMeta: metav1.ObjectMeta{Name: "p"}, Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "c"}, ImageName: "img", Machines: map[string]v1.MachineSettings{"n1": {}},
		}},
	)
	eventually(t, func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		if pin := c.Status.Images["img"]; pin.Reference != tag || pin.Digest != digest {
			return fmt.Errorf("pin %+v, want %s; conditions %+v", pin, digest, c.Status.Conditions)
		}
		return condition(c.Status.Conditions, controllers.ConditionImagesPinned, metav1.ConditionTrue, controllers.ReasonPinned)
	})
}
