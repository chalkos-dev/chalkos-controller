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

// TestAClusterReadsItsImageFromTheClusterRegistry: the image is only available from a TLS mirror,
// like the chalkos-k8s cluster registry. The mirror has a certificate of the cluster CA and
// requires a client certificate from it. The registry in the image reference, registry.invalid,
// does not exist. The Machine must still get the image's root hash, and the mirror must have seen
// the controller's admin certificate.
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
	// The node must run a config, or its Machine would not compare images. The cluster is paused so
	// that no run upgrades the node.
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

// TestAClusterPinsATagThroughTheClusterRegistry: the image's tag resolves through the node's Mirror
// and Registry documents. The registry in the tag does not exist; only a TLS mirror that asks for a
// client certificate of the cluster's CA serves the image. status.images must pin the digest from
// the mirror.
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
