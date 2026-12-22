package provision_test

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	krort "github.com/kubernetes-sigs/kro/pkg/graphengine/runtime"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
)

var update = flag.Bool("update", false, "write the golden files of TestExampleClasses")

// exampleClass reads the ProvisionClass from examples/kubevirt/classes/<name>.yaml, where it is the
// first document.
func exampleClass(t *testing.T, name string) *api.ProvisionClass {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "kubevirt", "classes", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	first, _, _ := bytes.Cut(raw, []byte("\n---\n"))
	var c api.ProvisionClass
	if err := yaml.UnmarshalStrict(first, &c); err != nil {
		t.Fatal(err)
	}
	return &c
}

// render evaluates the class once with the values, for the Provision e2e/prod-api, and returns the
// templates' objects as YAML. refs has the objects each ref finds. status has the status each
// template's objects get.
func render(t *testing.T, class *api.ProvisionClass, values map[string]any, c provision.Chalkos, refs map[string][]*unstructured.Unstructured, status map[string]map[string]any) []byte {
	t.Helper()
	if _, err := liveEngine(t).Check(class); err != nil {
		t.Fatal(err)
	}
	p := &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "prod-api", Namespace: "e2e"}, Spec: api.ProvisionSpec{Values: js(t, values)}}
	u, err := provision.Instance(class, p, c)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := liveEngine(t).Runtime(class, u)
	if err != nil {
		t.Fatal(err)
	}
	visit := func(_ context.Context, n *krort.Node, desired []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
		if objs, ok := refs[n.ID()]; ok {
			return objs, nil
		}
		live := make([]*unstructured.Unstructured, 0, len(desired))
		for _, d := range desired {
			d = d.DeepCopy()
			if s, ok := status[n.ID()]; ok {
				d.Object["status"] = s
			}
			live = append(live, d)
		}
		return live, nil
	}
	w, err := provision.WalkGraph(t.Context(), rt, visit)
	if err != nil || len(w.Pending) > 0 || len(w.NotReady) > 0 {
		t.Fatalf("walk: pending %v, not ready %v, %v", w.Pending, w.NotReady, err)
	}
	var out bytes.Buffer
	for _, n := range rt.Nodes() {
		if n.Kind() != compiler.NodeKindTemplate {
			continue
		}
		for _, o := range w.Resolved[n.ID()] {
			o = o.DeepCopy()
			delete(o.Object, "status")
			b, err := yaml.Marshal(o.Object)
			if err != nil {
				t.Fatal(err)
			}
			out.WriteString("---\n")
			out.Write(b)
		}
	}
	return out.Bytes()
}

// golden compares got with testdata/<name>.golden.yaml. The flag -update rewrites the file.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden.yaml")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from %s; run go test ./pkg/provision -run TestExampleClasses -update and review the diff\n%s", name, path, got)
	}
}

const bootDisk = "docker://ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-kvm-disk@sha256:b64e274012af43e1a6b646531537c9237243a9a5328f4a95383d6e178c77a34e"

// launcher returns the running virt-launcher pod of the member w-abcde in the pool workers of
// cluster prod.
func launcher() *unstructured.Unstructured { return launcherOf("w-abcde", "10.244.0.17") }

// launcherOf returns the running virt-launcher pod of a member in the pool workers of cluster prod.
func launcherOf(member, ip string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": "virt-launcher-" + member + "-x", "namespace": "e2e", "labels": map[string]any{
			"kubevirt.io": "virt-launcher", "fleet.chalkos.dev/cluster": "prod", "fleet.chalkos.dev/pool": "workers",
			"fleet.chalkos.dev/machine": member}},
		"status": map[string]any{"phase": "Running", "podIP": ip}}}
}

// vmi returns the VMI of a member in the pool workers of cluster prod, running on host. evacuating
// is the node a drain moves it away from, or "".
func vmi(member, host, evacuating string) *unstructured.Unstructured {
	status := map[string]any{"nodeName": host}
	if evacuating != "" {
		status["evacuationNodeName"] = evacuating
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachineInstance",
		"metadata": map[string]any{"name": member, "namespace": "e2e", "labels": map[string]any{
			"fleet.chalkos.dev/cluster": "prod", "fleet.chalkos.dev/pool": "workers", "fleet.chalkos.dev/machine": member}},
		"status": status}}
}

// The example classes compile against the API server, and their output matches the golden files.
func TestExampleClasses(t *testing.T) {
	workers := provision.Chalkos{Cluster: "prod", Pool: "workers", Members: []provision.Member{{Name: "w-abcde"}}}
	t.Run("kubevirt-node", func(t *testing.T) {
		got := render(t, exampleClass(t, "kubevirt-node"), map[string]any{"memory": "2Gi", "bootDisk": bootDisk},
			workers, map[string][]*unstructured.Unstructured{"launchers": {launcher()}, "vmis": {vmi("w-abcde", "kind-worker2", "")}}, nil)
		golden(t, "kubevirt-node", got)
	})
	t.Run("kubevirt-node-secure-boot", func(t *testing.T) {
		got := render(t, exampleClass(t, "kubevirt-node"),
			map[string]any{"bootDisk": bootDisk, "secureBoot": true, "storageClass": "ceph-block", "diskSize": "40Gi", "cpu": 4},
			workers, map[string][]*unstructured.Unstructured{"launchers": {launcher()}, "vmis": {vmi("w-abcde", "kind-worker2", "")}}, nil)
		golden(t, "kubevirt-node-secure-boot", got)
	})
	// When w-a's host is drained, w-a's Machine asks to be replaced and w-b's does not.
	t.Run("kubevirt-node-evacuating", func(t *testing.T) {
		got := render(t, exampleClass(t, "kubevirt-node"),
			map[string]any{"bootDisk": bootDisk, "nodeSelector": map[string]any{"example.chalkos.dev/vm-pool": "workers"}},
			provision.Chalkos{Cluster: "prod", Pool: "workers", Members: []provision.Member{{Name: "w-a"}, {Name: "w-b"}}},
			map[string][]*unstructured.Unstructured{
				"launchers": {launcherOf("w-a", "10.244.0.17"), launcherOf("w-b", "10.244.1.5")},
				"vmis":      {vmi("w-a", "kind-worker2", "kind-worker2"), vmi("w-b", "kind-worker3", "")},
			}, nil)
		golden(t, "kubevirt-node-evacuating", got)
	})
	t.Run("service-lb", func(t *testing.T) {
		got := render(t, exampleClass(t, "service-lb"),
			map[string]any{"endpoint": "api", "pool": "control-plane", "ports": []any{map[string]any{"name": "apiserver", "port": 6443}}},
			provision.Chalkos{Cluster: "prod"}, nil,
			map[string]map[string]any{"svc": {"loadBalancer": map[string]any{"ingress": []any{map[string]any{"ip": "172.18.255.10"}}}}})
		golden(t, "service-lb", got)
	})
}

// While a member's launcher pod has no address, its Machine is pending, but the VM is created.
func TestKubevirtNodeWaitsForTheAddress(t *testing.T) {
	class := exampleClass(t, "kubevirt-node")
	p := &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "workers", Namespace: "e2e"},
		Spec: api.ProvisionSpec{Values: js(t, map[string]any{"bootDisk": bootDisk})}}
	u, err := provision.Instance(class, p, provision.Chalkos{Cluster: "prod", Pool: "workers", Members: []provision.Member{{Name: "w-abcde"}}})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := liveEngine(t).Runtime(class, u)
	if err != nil {
		t.Fatal(err)
	}
	scheduling := launcher()
	scheduling.Object["status"] = map[string]any{"phase": "Pending"}
	w, err := provision.WalkGraph(t.Context(), rt, func(_ context.Context, n *krort.Node, desired []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
		if n.ID() == "launchers" {
			return []*unstructured.Unstructured{scheduling}, nil
		}
		return desired, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Resolved["vms"]) != 1 || len(w.Pending) != 1 || w.Pending[0] != "machines" {
		t.Errorf("vms %d, pending %v; want one VM and machines pending", len(w.Resolved["vms"]), w.Pending)
	}
}

// The Endpoint of service-lb waits for the load balancer's address.
func TestServiceLBWaitsForTheAddress(t *testing.T) {
	class := exampleClass(t, "service-lb")
	p := &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "prod-api", Namespace: "e2e"},
		Spec: api.ProvisionSpec{Values: js(t, map[string]any{"endpoint": "api", "pool": "control-plane",
			"ports": []any{map[string]any{"name": "apiserver", "port": 6443}}})}}
	u, err := provision.Instance(class, p, provision.Chalkos{Cluster: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := liveEngine(t).Runtime(class, u)
	if err != nil {
		t.Fatal(err)
	}
	w, err := provision.WalkGraph(t.Context(), rt, func(_ context.Context, _ *krort.Node, desired []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
		return desired, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Resolved["svc"]) != 1 || len(w.Pending) != 1 || w.Pending[0] != "endpoint" {
		t.Errorf("svc %d, pending %v; want the Service and endpoint pending", len(w.Resolved["svc"]), w.Pending)
	}
}
