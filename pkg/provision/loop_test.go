package provision_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// ns creates a namespace of its own for the test.
func ns(t *testing.T) string {
	t.Helper()
	useEnv(t)
	n := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "p-" + rand.String(6)}}
	if err := k8sClient.Create(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	return n.Name
}

// machinesClass makes a ConfigMap standing for each member's VM and a Machine with the address of
// the member's running Pod.
func machinesClass(t *testing.T) *api.ProvisionClass {
	c := nodesClass(t)
	c.Name = "machines"
	c.Spec.Resources[2] = api.ProvisionResource{ID: "machines", ForEach: []map[string]string{{"m": "${schema.spec.chalkos.members}"}},
		Template: js(t, map[string]any{
			"apiVersion": "fleet.chalkos.dev/v1alpha1", "kind": "Machine",
			"metadata": map[string]any{"name": "${m.name}"},
			"spec": map[string]any{
				"clusterRef": map[string]any{"name": "${schema.spec.chalkos.cluster}"},
				"poolRef":    map[string]any{"name": "${schema.spec.chalkos.pool}"},
				"address":    "${pods.filter(p, 'machine' in p.metadata.labels && p.metadata.labels['machine'] == m.name && p.status.phase == 'Running')[0].status.podIP}",
			},
		})}
	return c
}

// runPod creates a running Pod of the member with the address.
func runPod(t *testing.T, namespace, member, ip string) {
	t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: member + "-launcher", Namespace: namespace,
		Labels: map[string]string{"pool": "w", "machine": member}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}}}
	if err := k8sClient.Create(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	p.Status = corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip}
	if err := k8sClient.Status().Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}

// pass runs one evaluation and application of the class for the members, as the reconciler
// does, and returns the result.
func pass(t *testing.T, l *provision.Loop, p *api.Provision, class *api.ProvisionClass, members ...string) provision.Result {
	t.Helper()
	c := provision.Chalkos{Cluster: "prod", Pool: "w"}
	for _, m := range members {
		c.Members = append(c.Members, provision.Member{Name: m})
	}
	u, err := provision.Instance(class, p, c)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := liveEngine(t).Runtime(class, u)
	if err != nil {
		t.Fatal(err)
	}
	res, err := l.Reconcile(t.Context(), p, rt, p.Status.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	p.Status.Inventory = res.Inventory
	return res
}

func loop() *provision.Loop {
	return &provision.Loop{Client: k8sClient, Reader: k8sClient, Discovery: discoveryClient}
}

func provisionIn(t *testing.T, namespace string) *api.Provision {
	p := provisionOf(t, map[string]any{"zone": "a"})
	p.Namespace = namespace
	return p
}

// inventory is the inventory as "<Kind>/<name>@<wave>".
func inventory(res provision.Result) []string {
	var out []string
	for _, o := range res.Inventory {
		out = append(out, fmt.Sprintf("%s/%s@%d", o.Kind, o.Name, o.Wave))
	}
	return out
}

// The loop applies the resolved objects with the provision label, keeps a pending resource's
// objects as they are, and records what it applied.
func TestLoopApplies(t *testing.T) {
	namespace := ns(t)
	p, l, class := provisionIn(t, namespace), loop(), machinesClass(t)
	res := pass(t, l, p, class, "a")
	if !slices.Equal(res.Pending, []string{"machines"}) {
		t.Fatalf("pending = %v", res.Pending)
	}
	var vm corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: "a"}, &vm); err != nil {
		t.Fatal(err)
	}
	if vm.Labels[api.LabelProvision] != "workers" || vm.Labels["pool"] != "w" {
		t.Errorf("labels = %v", vm.Labels)
	}
	runPod(t, namespace, "a", "10.244.0.7")
	res = pass(t, l, p, class, "a")
	if len(res.Pending) != 0 {
		t.Fatalf("pending = %v", res.Pending)
	}
	var m v1.Machine
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: "a"}, &m); err != nil {
		t.Fatal(err)
	}
	if m.Spec.Address != "10.244.0.7" || m.Labels[api.LabelProvision] != "workers" || m.Labels[v1.LabelCluster] != "prod" {
		t.Errorf("Machine = %+v", m)
	}
	if want := []string{"ConfigMap/a@2", "Machine/a@3"}; !slices.Equal(inventory(res), want) {
		t.Errorf("inventory = %v, want %v", inventory(res), want)
	}
}

// An object of the name that the Provision did not make is left alone and reported.
func TestLoopRefusesForeignObjects(t *testing.T) {
	namespace := ns(t)
	if err := k8sClient.Create(t.Context(), &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: namespace}}); err != nil {
		t.Fatal(err)
	}
	res := pass(t, loop(), provisionIn(t, namespace), machinesClass(t), "a")
	if !slices.Equal(res.Conflicts, []string{"ConfigMap a (the Provision did not make it)"}) {
		t.Errorf("conflicts = %v", res.Conflicts)
	}
	var cm corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: "a"}, &cm); err != nil || cm.Labels[api.LabelProvision] != "" {
		t.Errorf("ConfigMap a = %+v, %v", cm.Labels, err)
	}
}

// Later resources read a collection's live objects, such as the uid the API server gave them.
func TestLoopPublishesLiveObjects(t *testing.T) {
	namespace := ns(t)
	class := machinesClass(t)
	class.Spec.Resources = append(class.Spec.Resources, api.ProvisionResource{ID: "uids", Template: js(t, map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "uids"},
		"data":     map[string]any{"first": "${vms[0].metadata.uid}"},
	})})
	pass(t, loop(), provisionIn(t, namespace), class, "a")
	var vm, uids corev1.ConfigMap
	for name, o := range map[string]*corev1.ConfigMap{"a": &vm, "uids": &uids} {
		if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: name}, o); err != nil {
			t.Fatal(err)
		}
	}
	if uids.Data["first"] != string(vm.UID) {
		t.Errorf("uids = %v, want %s", uids.Data, vm.UID)
	}
}

// A member that leaves takes its Machine first; its other objects go once the Machine is gone,
// which a finalizer holds here as the remove phase does.
func TestLoopRemovesMachinesFirst(t *testing.T) {
	namespace := ns(t)
	p, l, class := provisionIn(t, namespace), loop(), machinesClass(t)
	runPod(t, namespace, "a", "10.244.0.7")
	pass(t, l, p, class, "a")
	var m v1.Machine
	key := client.ObjectKey{Namespace: namespace, Name: "a"}
	if err := k8sClient.Get(t.Context(), key, &m); err != nil {
		t.Fatal(err)
	}
	m.Finalizers = []string{"test.chalkos.dev/remove-phase"}
	if err := k8sClient.Update(t.Context(), &m); err != nil {
		t.Fatal(err)
	}
	res := pass(t, l, p, class) // no members
	if res.Removing != 2 {
		t.Fatalf("removing = %d, inventory %+v", res.Removing, res.Inventory)
	}
	var vm corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), key, &vm); err != nil {
		t.Fatalf("the VM's ConfigMap went before its Machine: %v", err)
	}
	if err := k8sClient.Get(t.Context(), key, &m); err != nil {
		t.Fatal(err)
	}
	m.Finalizers = nil
	if err := k8sClient.Update(t.Context(), &m); err != nil {
		t.Fatal(err)
	}
	pass(t, l, p, class) // the Machine is gone: the ConfigMap's wave goes
	res = pass(t, l, p, class)
	if res.Removing != 0 || len(res.Inventory) != 0 {
		t.Fatalf("removing = %d, inventory %+v", res.Removing, res.Inventory)
	}
	if err := k8sClient.Get(t.Context(), key, &vm); !apierrors.IsNotFound(err) {
		t.Errorf("ConfigMap a = %v, want gone", err)
	}
}

// An Endpoint whose Cluster exists stays when the Provision goes, and goes with its Cluster.
func TestLoopHoldsEndpointsInUse(t *testing.T) {
	namespace := ns(t)
	cluster := &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "prod", Namespace: namespace}}
	ep := &v1.Endpoint{ObjectMeta: metav1.ObjectMeta{Name: "prod-api", Namespace: namespace,
		Labels: map[string]string{api.LabelProvision: "api"}},
		Spec: v1.EndpointSpec{ClusterRef: v1.LocalRef{Name: "prod"}, Name: "api", Addresses: []string{"172.18.255.10"}}}
	for _, o := range []client.Object{cluster, ep} {
		if err := k8sClient.Create(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	p := &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: namespace}}
	last := []api.ProvisionObject{{APIVersion: "fleet.chalkos.dev/v1alpha1", Kind: "Endpoint", Name: "prod-api", UID: ep.UID, Node: "endpoint", Wave: 3}}
	res, err := loop().Remove(t.Context(), p, last)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Held) != 1 || res.Removing != 1 {
		t.Fatalf("held = %v, removing = %d", res.Held, res.Removing)
	}
	if err := k8sClient.Delete(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	if res, err = loop().Remove(t.Context(), p, res.Inventory); err != nil || len(res.Held) != 0 {
		t.Fatalf("held = %v, %v", res.Held, err)
	}
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(ep), ep); !apierrors.IsNotFound(err) {
		t.Errorf("Endpoint = %v, want gone", err)
	}
}

// setPodIP moves the member's Pod to another address, as a restarted VM's launcher.
func setPodIP(t *testing.T, namespace, member, ip string) {
	t.Helper()
	var p corev1.Pod
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: member + "-launcher"}, &p); err != nil {
		t.Fatal(err)
	}
	p.Status.PodIP = ip
	if err := k8sClient.Status().Update(t.Context(), &p); err != nil {
		t.Fatal(err)
	}
}

// A Machine whose node was installed keeps the address it was installed and joined under, and
// the loop reports the change; one that was never installed takes the new address.
func TestLoopKeepsAnInstalledMachinesAddress(t *testing.T) {
	for _, tc := range []struct {
		name      string
		installed bool
		want      string
		changed   []provision.AddressChange
	}{
		{"installed", true, "10.200.1.5", []provision.AddressChange{{Machine: "b", From: "10.200.1.5", To: "10.200.2.7"}}},
		{"never installed", false, "10.200.2.7", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			namespace := ns(t)
			p, l, class := provisionIn(t, namespace), loop(), machinesClass(t)
			runPod(t, namespace, "b", "10.200.1.5")
			pass(t, l, p, class, "b")
			var m v1.Machine
			if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: "b"}, &m); err != nil {
				t.Fatal(err)
			}
			if tc.installed {
				m.Status.OS = &v1.MachineOS{RootHash: "sha256:abc"}
				if err := k8sClient.Status().Update(t.Context(), &m); err != nil {
					t.Fatal(err)
				}
			}
			setPodIP(t, namespace, "b", "10.200.2.7")
			res := pass(t, l, p, class, "b")
			if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: "b"}, &m); err != nil {
				t.Fatal(err)
			}
			if m.Spec.Address != tc.want || !slices.Equal(res.AddressChanged, tc.changed) {
				t.Errorf("address %s, changed %+v; want %s, %+v", m.Spec.Address, res.AddressChanged, tc.want, tc.changed)
			}
		})
	}
}

// replace deletes the namespace's ConfigMap a and makes another of the name, with the labels of
// the one it replaces and its data, and returns it.
func replace(t *testing.T, namespace string) *corev1.ConfigMap {
	t.Helper()
	key := client.ObjectKey{Namespace: namespace, Name: "a"}
	var old corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), key, &old); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Delete(t.Context(), &old); err != nil {
		t.Fatal(err)
	}
	repl := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: namespace, Labels: old.Labels}, Data: old.Data}
	if err := k8sClient.Create(t.Context(), repl); err != nil {
		t.Fatal(err)
	}
	if repl.Generation != old.Generation {
		t.Fatalf("generation %d, replaced %d", repl.Generation, old.Generation)
	}
	return repl
}

// untouched fails t unless the ConfigMap is as it was.
func untouched(t *testing.T, cm *corev1.ConfigMap) {
	t.Helper()
	var now corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(cm), &now); err != nil {
		t.Fatalf("the replacement is gone: %v", err)
	}
	if now.UID != cm.UID || now.ResourceVersion != cm.ResourceVersion {
		t.Errorf("the replacement changed: uid %s, resourceVersion %s; was %s, %s", now.UID, now.ResourceVersion, cm.UID, cm.ResourceVersion)
	}
}

// entryOf is the inventory's entry of the kind and name.
func entryOf(t *testing.T, inv []api.ProvisionObject, kind, name string) api.ProvisionObject {
	t.Helper()
	i := slices.IndexFunc(inv, func(o api.ProvisionObject) bool { return o.Kind == kind && o.Name == name })
	if i < 0 {
		t.Fatalf("no %s %s in the inventory %+v", kind, name, inv)
	}
	return inv[i]
}

// An object that took the name of one the Provision made, with its labels and generation, is
// neither applied nor removed: the loop reports it, keeps the entry of the object it made, and
// makes that object again once the replacement is gone.
func TestLoopLeavesAReplacementAlone(t *testing.T) {
	t.Run("before a spec change", func(t *testing.T) {
		namespace := ns(t)
		p, l, class := provisionIn(t, namespace), loop(), machinesClass(t)
		pass(t, l, p, class, "a")
		made := entryOf(t, p.Status.Inventory, "ConfigMap", "a")
		if made.UID == "" {
			t.Fatalf("no uid in %+v", made)
		}
		repl := replace(t, namespace)
		p.Spec.Values = js(t, map[string]any{"zone": "b"})
		res := pass(t, l, p, class, "a")
		if want := []string{"ConfigMap a (it replaced the Provision's object of uid " + string(made.UID) + ")"}; !slices.Equal(res.Conflicts, want) {
			t.Errorf("conflicts = %v, want %v", res.Conflicts, want)
		}
		untouched(t, repl)
		if e := entryOf(t, res.Inventory, "ConfigMap", "a"); e.UID != made.UID {
			t.Errorf("entry uid %s, want %s", e.UID, made.UID)
		}
		if err := k8sClient.Delete(t.Context(), repl); err != nil {
			t.Fatal(err)
		}
		res = pass(t, l, p, class, "a")
		var again corev1.ConfigMap
		if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(repl), &again); err != nil {
			t.Fatal(err)
		}
		if e := entryOf(t, res.Inventory, "ConfigMap", "a"); len(res.Conflicts) != 0 || e.UID != again.UID {
			t.Errorf("conflicts %v, entry uid %s, want none and %s", res.Conflicts, e.UID, again.UID)
		}
	})
	t.Run("before removal", func(t *testing.T) {
		namespace := ns(t)
		p, l, class := provisionIn(t, namespace), loop(), machinesClass(t)
		pass(t, l, p, class, "a")
		made := entryOf(t, p.Status.Inventory, "ConfigMap", "a")
		repl := replace(t, namespace)
		res, err := l.Remove(t.Context(), p, p.Status.Inventory)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Conflicts) != 1 || len(res.Inventory) != 1 || res.Inventory[0].UID != made.UID {
			t.Errorf("conflicts %v, inventory %+v; want one of each, of uid %s", res.Conflicts, res.Inventory, made.UID)
		}
		untouched(t, repl)
		if err := k8sClient.Delete(t.Context(), repl); err != nil {
			t.Fatal(err)
		}
		if res, err = l.Remove(t.Context(), p, res.Inventory); err != nil || len(res.Inventory) != 0 {
			t.Errorf("inventory %+v, %v; want empty", res.Inventory, err)
		}
	})
}

// Removal waits on an object of an entry that is not the Provision's, such as someone's own
// Machine that replaced the Provision's: it neither deletes it nor goes on to the objects the
// Machine needs, such as its VM. It reports the object and keeps every entry, until someone
// deletes the object.
func TestLoopRemovalWaitsOnAConflict(t *testing.T) {
	namespace := ns(t)
	p, l, class := provisionIn(t, namespace), loop(), machinesClass(t)
	runPod(t, namespace, "a", "10.244.0.7")
	pass(t, l, p, class, "a")
	made := entryOf(t, p.Status.Inventory, "Machine", "a")
	key := client.ObjectKey{Namespace: namespace, Name: "a"}
	var m v1.Machine
	if err := k8sClient.Get(t.Context(), key, &m); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Delete(t.Context(), &m); err != nil {
		t.Fatal(err)
	}
	own := &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: namespace}, Spec: m.Spec}
	if err := k8sClient.Create(t.Context(), own); err != nil {
		t.Fatal(err)
	}
	res, err := l.Remove(t.Context(), p, p.Status.Inventory)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"Machine a (it replaced the Provision's object of uid " + string(made.UID) + "; removal waits until someone deletes it)"}
	if !slices.Equal(res.Conflicts, want) || res.Removing != 2 || len(res.Inventory) != 2 {
		t.Fatalf("conflicts %v, removing %d, inventory %+v; want %v and both entries", res.Conflicts, res.Removing, res.Inventory, want)
	}
	var vm corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), key, &vm); err != nil || vm.DeletionTimestamp != nil {
		t.Fatalf("the VM's ConfigMap went before the Machine: %v", err)
	}
	if err := k8sClient.Get(t.Context(), key, &m); err != nil || m.UID != own.UID || m.DeletionTimestamp != nil {
		t.Fatalf("Machine a = %v, uid %s, deleting %v; want %s left alone", err, m.UID, m.DeletionTimestamp, own.UID)
	}

	if err := k8sClient.Delete(t.Context(), own); err != nil {
		t.Fatal(err)
	}
	if res, err = l.Remove(t.Context(), p, res.Inventory); err != nil || len(res.Conflicts) != 0 {
		t.Fatalf("conflicts %v, %v", res.Conflicts, err)
	}
	if err := k8sClient.Get(t.Context(), key, &vm); !apierrors.IsNotFound(err) {
		t.Errorf("ConfigMap a = %v, want gone", err)
	}
	if res, err = l.Remove(t.Context(), p, res.Inventory); err != nil || len(res.Inventory) != 0 {
		t.Errorf("inventory %+v, %v; want empty", res.Inventory, err)
	}
}

// A pass whose result is lost, as when the controller stops between applying and writing the
// status, leaves objects the inventory does not name or names by an older uid. The next pass
// takes them over: it makes no other object and removes none.
func TestLoopConvergesAfterALostPass(t *testing.T) {
	namespace := ns(t)
	p, l, class := provisionIn(t, namespace), loop(), machinesClass(t)
	runPod(t, namespace, "a", "10.244.0.7")
	lost := *p
	pass(t, l, &lost, class, "a") // the first objects, unrecorded
	res := pass(t, l, p, class, "a")
	if len(res.Conflicts) != 0 || len(res.Inventory) != 2 {
		t.Fatalf("conflicts %v, inventory %+v", res.Conflicts, res.Inventory)
	}
	key := client.ObjectKey{Namespace: namespace, Name: "a"}
	var vm corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), key, &vm); err != nil {
		t.Fatal(err)
	}
	if e := entryOf(t, res.Inventory, "ConfigMap", "a"); e.UID != vm.UID {
		t.Fatalf("entry uid %s, want %s", e.UID, vm.UID)
	}
	// Someone deletes the VM's ConfigMap; the pass that makes it again is lost.
	if err := k8sClient.Delete(t.Context(), &vm); err != nil {
		t.Fatal(err)
	}
	lost = *p
	pass(t, l, &lost, class, "a")
	res = pass(t, l, p, class, "a")
	var again corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), key, &again); err != nil {
		t.Fatal(err)
	}
	if e := entryOf(t, res.Inventory, "ConfigMap", "a"); len(res.Conflicts) != 0 || e.UID != again.UID || again.UID == vm.UID {
		t.Errorf("conflicts %v, entry uid %s; want none and %s", res.Conflicts, e.UID, again.UID)
	}
}

// gadgetClass makes one Gadget of the version.
func gadgetClass(t *testing.T, version string) *api.ProvisionClass {
	return &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: "gadgets"}, Spec: api.ProvisionClassSpec{
		Schema: js(t, map[string]any{"zone": "string"}),
		Resources: []api.ProvisionResource{{ID: "gadget", Template: js(t, map[string]any{
			"apiVersion": "test.chalkos.dev/" + version, "kind": "Gadget",
			"metadata": map[string]any{"name": "g"},
			"spec":     map[string]any{"zone": "${schema.spec.zone}"},
		})}},
	}}
}

// gadget reads the namespace's Gadget g.
func gadget(t *testing.T, namespace string) (*unstructured.Unstructured, error) {
	t.Helper()
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("test.chalkos.dev/v1")
	u.SetKind("Gadget")
	return u, k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: "g"}, u)
}

// A class that moves an object to another served version of its kind keeps the object: the
// inventory keeps one entry of the same uid, under the new version, and nothing is removed.
func TestLoopKeepsAnObjectAcrossVersions(t *testing.T) {
	namespace := ns(t)
	p, l := provisionIn(t, namespace), loop()
	pass(t, l, p, gadgetClass(t, "v1beta1"))
	before, err := gadget(t, namespace)
	if err != nil {
		t.Fatal(err)
	}
	res := pass(t, l, p, gadgetClass(t, "v1"))
	if res.Removing != 0 || len(res.Inventory) != 1 {
		t.Fatalf("removing %d, inventory %+v", res.Removing, res.Inventory)
	}
	if e := res.Inventory[0]; e.APIVersion != "test.chalkos.dev/v1" || e.UID != before.GetUID() {
		t.Errorf("entry %+v, want test.chalkos.dev/v1 of uid %s", e, before.GetUID())
	}
	after, err := gadget(t, namespace)
	if err != nil {
		t.Fatalf("the Gadget is gone: %v", err)
	}
	if after.GetUID() != before.GetUID() || after.GetDeletionTimestamp() != nil {
		t.Errorf("Gadget uid %s, deleting %v; want %s, not deleting", after.GetUID(), after.GetDeletionTimestamp(), before.GetUID())
	}
}

// An entry of a version the API server no longer serves, as an older class's, is still removed:
// the loop reads and deletes the object through a version it serves.
func TestLoopRemovesAnObjectOfARetiredVersion(t *testing.T) {
	namespace := ns(t)
	p, l := provisionIn(t, namespace), loop()
	pass(t, l, p, gadgetClass(t, "v1beta1"))
	last := slices.Clone(p.Status.Inventory)
	last[0].APIVersion = "test.chalkos.dev/v1alpha1"
	res, err := l.Remove(t.Context(), p, last)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gadget(t, namespace); !apierrors.IsNotFound(err) {
		t.Errorf("Gadget = %v, want gone", err)
	}
	// The next pass finds it gone.
	if res, err = l.Remove(t.Context(), p, res.Inventory); err != nil || len(res.Inventory) != 0 {
		t.Errorf("inventory %+v, %v; want empty", res.Inventory, err)
	}
}

// serve sets whether the API server serves the version of the CRD, and waits until its discovery
// says so.
func serve(t *testing.T, crd, version string, served bool) {
	t.Helper()
	// Without the test's cancel, to serve the version again in a cleanup.
	ctx := context.WithoutCancel(t.Context())
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("apiextensions.k8s.io/v1")
	u.SetKind("CustomResourceDefinition")
	if err := k8sClient.Get(ctx, client.ObjectKey{Name: crd}, u); err != nil {
		t.Fatal(err)
	}
	versions, _, _ := unstructured.NestedSlice(u.Object, "spec", "versions")
	for _, v := range versions {
		if v := v.(map[string]any); v["name"] == version {
			v["served"] = served
		}
	}
	if err := unstructured.SetNestedSlice(u.Object, versions, "spec", "versions"); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Update(ctx, u); err != nil {
		t.Fatal(err)
	}
	group, _, _ := unstructured.NestedString(u.Object, "spec", "group")
	kind, _, _ := unstructured.NestedString(u.Object, "spec", "names", "kind")
	gv := group + "/" + version
	err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 30*time.Second, true, func(context.Context) (bool, error) {
		rs, err := discoveryClient.ServerResourcesForGroupVersion(gv)
		if err != nil && !apierrors.IsNotFound(err) {
			return false, err
		}
		lists := rs != nil && slices.ContainsFunc(rs.APIResources, func(r metav1.APIResource) bool { return r.Kind == kind })
		return lists == served, nil
	})
	if err != nil {
		t.Fatalf("%s served %v: %v", gv, served, err)
	}
}

// A client that read an object through a version before the API server stopped serving it still
// maps the kind to that version, and reading through it answers NotFound rather than no match.
// Removal reads the object again through a version the API server serves before it takes the
// object for gone, and deletes it.
func TestLoopRemovesAnObjectOfAVersionRetiredSinceItsRead(t *testing.T) {
	namespace := ns(t)
	w := &unstructured.Unstructured{}
	w.SetAPIVersion("test.chalkos.dev/v1beta1")
	w.SetKind("Widget")
	w.SetName("w")
	w.SetNamespace(namespace)
	if err := k8sClient.Create(t.Context(), w); err != nil {
		t.Fatal(err)
	}
	last := []api.ProvisionObject{{APIVersion: "test.chalkos.dev/v1beta1", Kind: "Widget", Name: "w", UID: w.GetUID(), Node: "widget"}}
	serve(t, "widgets.test.chalkos.dev", "v1beta1", false)
	t.Cleanup(func() { serve(t, "widgets.test.chalkos.dev", "v1beta1", true) })
	p, l := provisionIn(t, namespace), loop()
	res, err := l.Remove(t.Context(), p, last)
	if err != nil {
		t.Fatal(err)
	}
	now := &unstructured.Unstructured{}
	now.SetAPIVersion("test.chalkos.dev/v1")
	now.SetKind("Widget")
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(w), now); !apierrors.IsNotFound(err) {
		t.Errorf("Widget = %v, inventory %+v; want gone", err, res.Inventory)
	}
	if res, err = l.Remove(t.Context(), p, res.Inventory); err != nil || len(res.Inventory) != 0 {
		t.Errorf("inventory %+v, %v; want empty", res.Inventory, err)
	}
}

// A pass restores the fields the Provision applies when someone changed them, though the
// generation stayed: a removed label and edited data. It keeps another manager's fields, and
// writes nothing for a change of status alone.
func TestLoopRestoresDrift(t *testing.T) {
	namespace := ns(t)
	p, l, class := provisionIn(t, namespace), loop(), machinesClass(t)
	runPod(t, namespace, "a", "10.244.0.7")
	pass(t, l, p, class, "a")
	key := client.ObjectKey{Namespace: namespace, Name: "a"}
	var vm corev1.ConfigMap
	if err := k8sClient.Get(t.Context(), key, &vm); err != nil {
		t.Fatal(err)
	}
	generation := vm.Generation
	delete(vm.Labels, "pool")
	delete(vm.Labels, api.LabelProvision)
	vm.Data["zone"], vm.Data["note"] = "b", "kept"
	if err := k8sClient.Update(t.Context(), &vm, client.FieldOwner("someone")); err != nil {
		t.Fatal(err)
	}
	if vm.Generation != generation {
		t.Fatalf("generation %d, was %d", vm.Generation, generation)
	}
	pass(t, l, p, class, "a")
	if err := k8sClient.Get(t.Context(), key, &vm); err != nil {
		t.Fatal(err)
	}
	if vm.Labels["pool"] != "w" || vm.Labels[api.LabelProvision] != "workers" || vm.Data["zone"] != "a" || vm.Data["note"] != "kept" {
		t.Errorf("labels %v, data %v", vm.Labels, vm.Data)
	}

	var m v1.Machine
	if err := k8sClient.Get(t.Context(), key, &m); err != nil {
		t.Fatal(err)
	}
	m.Status.Phase = v1.MachineRunning
	if err := k8sClient.Status().Update(t.Context(), &m); err != nil {
		t.Fatal(err)
	}
	pass(t, l, p, class, "a")
	var now v1.Machine
	if err := k8sClient.Get(t.Context(), key, &now); err != nil {
		t.Fatal(err)
	}
	if now.ResourceVersion != m.ResourceVersion {
		t.Errorf("the pass wrote the Machine whose status alone changed: resourceVersion %s, was %s", now.ResourceVersion, m.ResourceVersion)
	}
}

// failingDiscovery is discovery that cannot reach the API server.
type failingDiscovery struct{ discovery.DiscoveryInterface }

var errDiscovery = errors.New("discovery is down")

func (failingDiscovery) ServerGroups() (*metav1.APIGroupList, error) { return nil, errDiscovery }

// An object that reads as NotFound may still exist through another version, which only discovery
// tells. When discovery fails, removal keeps the entry and fails, so the Provision keeps its
// finalizer and removal tries again.
func TestLoopKeepsAnEntryWhenDiscoveryFails(t *testing.T) {
	namespace := ns(t)
	last := []api.ProvisionObject{{APIVersion: "test.chalkos.dev/v1beta1", Kind: "Widget", Name: "w", UID: "u1", Node: "widget"}}
	l := &provision.Loop{Client: k8sClient, Reader: k8sClient, Discovery: failingDiscovery{discoveryClient}}
	res, err := l.Remove(t.Context(), provisionIn(t, namespace), last)
	if !errors.Is(err, errDiscovery) || apierrors.IsNotFound(err) {
		t.Errorf("error %v, want the discovery error, not NotFound", err)
	}
	if len(res.Inventory) != 1 {
		t.Errorf("inventory %+v, want the entry kept", res.Inventory)
	}
}
