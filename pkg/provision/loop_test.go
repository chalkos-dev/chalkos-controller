package provision_test

import (
	"fmt"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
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

func loop() *provision.Loop { return &provision.Loop{Client: k8sClient, Reader: k8sClient} }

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
	if !slices.Equal(res.Conflicts, []string{"ConfigMap a"}) {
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
	last := []api.ProvisionObject{{APIVersion: "fleet.chalkos.dev/v1alpha1", Kind: "Endpoint", Name: "prod-api", Node: "endpoint", Wave: 3}}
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
