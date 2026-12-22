package provision_test

import (
	"context"
	"slices"
	"testing"

	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	krort "github.com/kubernetes-sigs/kro/pkg/graphengine/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
)

// pod returns a running Pod for the member with the given address.
func pod(member, ip string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": member + "-launcher", "labels": map[string]any{"pool": "w", "machine": member}},
		"status":   map[string]any{"phase": "Running", "podIP": ip},
	}}
}

// fixtures returns the Pods for every ref, and for a template the objects it renders.
func fixtures(pods ...*unstructured.Unstructured) provision.Visit {
	return func(_ context.Context, n *krort.Node, desired []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
		if n.Kind() == compiler.NodeKindRef {
			return pods, nil
		}
		return desired, nil
	}
}

func runtimeOf(t *testing.T, members ...string) *krort.Runtime {
	t.Helper()
	c := provision.Chalkos{Cluster: "prod", Pool: "w"}
	for _, m := range members {
		c.Members = append(c.Members, provision.Member{Name: m})
	}
	u, err := provision.Instance(nodesClass(t), provisionOf(t, map[string]any{"zone": "a"}), c)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := engine(t).Runtime(nodesClass(t), u)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// If every Pod is running, every resource renders, with the addresses from the Pods.
func TestWalkRendersEverything(t *testing.T) {
	w, err := provision.WalkGraph(t.Context(), runtimeOf(t, "a", "b"), fixtures(pod("a", "10.244.0.7"), pod("b", "10.244.0.8")))
	if err != nil {
		t.Fatal(err)
	}
	if len(w.Pending) != 0 {
		t.Fatalf("pending = %v", w.Pending)
	}
	var got []string
	for _, o := range w.Resolved["addresses"] {
		got = append(got, o.GetName()+"="+o.Object["data"].(map[string]any)["address"].(string))
	}
	if want := []string{"a-address=10.244.0.7", "b-address=10.244.0.8"}; !slices.Equal(got, want) {
		t.Errorf("addresses = %v, want %v", got, want)
	}
	if len(w.Resolved["vms"]) != 2 || w.Waves["addresses"] <= w.Waves["pods"] {
		t.Errorf("vms = %d, waves = %v", len(w.Resolved["vms"]), w.Waves)
	}
}

// If one member has no running Pod, the whole addresses resource is pending. The VMs still render.
func TestWalkPends(t *testing.T) {
	w, err := provision.WalkGraph(t.Context(), runtimeOf(t, "a", "b"), fixtures(pod("a", "10.244.0.7")))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.Pending, []string{"addresses"}) || len(w.Resolved["vms"]) != 2 {
		t.Errorf("pending = %v, vms = %d", w.Pending, len(w.Resolved["vms"]))
	}
}

// If a Visit returns ErrPending, the resource and everything that reads it are pending.
func TestWalkVisitPends(t *testing.T) {
	visit := func(_ context.Context, n *krort.Node, desired []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
		if n.ID() == "pods" {
			return nil, provision.ErrPending
		}
		return desired, nil
	}
	w, err := provision.WalkGraph(t.Context(), runtimeOf(t, "a"), visit)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.Pending, []string{"pods", "addresses"}) {
		t.Errorf("pending = %v", w.Pending)
	}
}

// The readyWhen of a ref with a selector checks every matching object. If one Pod is not running,
// everything that reads the Pods waits.
func TestWalkRefReadiness(t *testing.T) {
	class := nodesClass(t)
	class.Spec.Resources[1].ReadyWhen = []string{"${each.status.phase == 'Running'}"}
	u, err := provision.Instance(class, provisionOf(t, map[string]any{"zone": "a"}), provision.Chalkos{
		Cluster: "prod", Pool: "w", Members: []provision.Member{{Name: "a"}}})
	if err != nil {
		t.Fatal(err)
	}
	rt, err := engine(t).Runtime(class, u)
	if err != nil {
		t.Fatal(err)
	}
	starting := pod("b", "10.244.0.8")
	starting.Object["status"].(map[string]any)["phase"] = "Pending"
	w, err := provision.WalkGraph(t.Context(), rt, fixtures(pod("a", "10.244.0.7"), starting))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(w.NotReady, []string{"pods"}) || !slices.Equal(w.Pending, []string{"addresses"}) {
		t.Errorf("not ready = %v, pending = %v", w.NotReady, w.Pending)
	}
}
