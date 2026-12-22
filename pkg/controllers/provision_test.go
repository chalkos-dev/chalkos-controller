package controllers_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilrand "k8s.io/apimachinery/pkg/util/rand"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

func jsonOf(t *testing.T, v any) *apiextensionsv1.JSON {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return &apiextensionsv1.JSON{Raw: raw}
}

// vmClass imitates kubevirt-node, with ConfigMaps in place of VMs. For each member it creates a
// ConfigMap and a Machine with the address of the member's Pod, which it finds by the pool label.
func vmClass(t *testing.T, name string) *api.ProvisionClass {
	members := []map[string]string{{"m": "${schema.spec.chalkos.members}"}}
	return &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: api.ProvisionClassSpec{
		Schema: jsonOf(t, map[string]any{"size": "string | default=small"}),
		Resources: []api.ProvisionResource{
			{ID: "vms", ForEach: members, Template: jsonOf(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": "${m.name}"}, "data": map[string]any{"size": "${schema.spec.size}"}})},
			{ID: "pods", ExternalRef: &api.ExternalRef{APIVersion: "v1", Kind: "Pod", Metadata: api.ExternalRefMetadata{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"fleet.chalkos.dev/pool": "${schema.spec.chalkos.pool}"}}}}},
			{ID: "machines", ForEach: members, Template: jsonOf(t, map[string]any{
				"apiVersion": "fleet.chalkos.dev/v1alpha1", "kind": "Machine", "metadata": map[string]any{"name": "${m.name}"},
				"spec": map[string]any{
					"clusterRef": map[string]any{"name": "${schema.spec.chalkos.cluster}"},
					"poolRef":    map[string]any{"name": "${schema.spec.chalkos.pool}"},
					"address":    "${pods.filter(p, 'fleet.chalkos.dev/machine' in p.metadata.labels && p.metadata.labels['fleet.chalkos.dev/machine'] == m.name)[0].status.podIP}",
				}})},
		}}}
}

// classReady waits until the class has this Ready condition.
func classReady(t *testing.T, name string, status metav1.ConditionStatus, reason, msg string) *api.ProvisionClass {
	t.Helper()
	var c api.ProvisionClass
	eventually(t, func() error {
		if err := get(t, "", name, &c); err != nil {
			return err
		}
		return ready(c.Status.Conditions, status, reason, msg)
	})
	return &c
}

// A class that compiles is Ready and Permitted, and its status lists the fleet.chalkos.dev kinds it
// creates. A class that sets a namespace is not Ready.
func TestProvisionClassStatus(t *testing.T) {
	suffix := utilrand.String(5)
	good, bad := vmClass(t, "vm-"+suffix), vmClass(t, "bad-"+suffix)
	bad.Spec.Resources[0].Template = jsonOf(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "x", "namespace": "kube-system"}})
	create(t, "", good, bad)
	c := classReady(t, good.Name, metav1.ConditionTrue, controllers.ReasonCompiled, "")
	if !meta.IsStatusConditionTrue(c.Status.Conditions, api.ConditionPermitted) || !slices.Equal(c.Status.Outputs, []string{"Machine"}) {
		t.Errorf("conditions %+v, outputs %v", c.Status.Conditions, c.Status.Outputs)
	}
	classReady(t, bad.Name, metav1.ConditionFalse, controllers.ReasonCompileFailed,
		"resource vms names a namespace; every object is in the Provision's namespace")
}

// The controller needs get, list and watch on the resource of an externalRef. With only get and
// list on ConfigMaps, watch is reported as missing.
func TestProvisionClassNeedsWatchOnRefs(t *testing.T) {
	user := "refs-" + utilrand.String(5)
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: user}, Rules: []rbacv1.PolicyRule{{
		APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get", "list"}}}}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: user},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: user},
		Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: user}}}
	create(t, "", role, binding)
	r := &controllers.ProvisionClassReconciler{Client: userClient(t, user)}
	checked := provision.Checked{Nodes: []provision.CheckedNode{{ID: "cms", GVR: corev1.SchemeGroupVersion.WithResource("configmaps")}}}
	missing, err := r.Missing(t.Context(), checked)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"watch core/configmaps"}; !slices.Equal(missing, want) {
		t.Errorf("missing = %v, want %v", missing, want)
	}
}

// A class that uses a kind the API server does not serve yet becomes Ready once the CRD is
// installed.
func TestProvisionClassWaitsForItsKind(t *testing.T) {
	group := utilrand.String(5) + ".example.com"
	class := &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: "widgets-" + group}, Spec: api.ProvisionClassSpec{
		Resources: []api.ProvisionResource{{ID: "w", Template: jsonOf(t, map[string]any{"apiVersion": group + "/v1", "kind": "Widget",
			"metadata": map[string]any{"name": "${schema.metadata.name}"}})}}}}
	create(t, "", class)
	classReady(t, class.Name, metav1.ConditionFalse, controllers.ReasonKindNotServed, "")
	crd := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": "widgets." + group},
		"spec": map[string]any{"group": group, "scope": "Namespaced",
			"names": map[string]any{"plural": "widgets", "singular": "widget", "kind": "Widget", "listKind": "WidgetList"},
			"versions": []any{map[string]any{"name": "v1", "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{"type": "object", "x-kubernetes-preserve-unknown-fields": true}}}}},
	}}
	create(t, "", crd)
	classReady(t, class.Name, metav1.ConditionTrue, controllers.ReasonCompiled, "")
}

// launcher creates a running Pod in place of a member's virt-launcher.
func launcher(t *testing.T, ns, member, ip string) {
	t.Helper()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: member + "-launcher",
		Labels: map[string]string{"fleet.chalkos.dev/pool": "p", "fleet.chalkos.dev/machine": member}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}}}
	create(t, ns, p)
	p.Status = corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip}
	if err := k8sClient.Status().Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}

// members waits until the Provision has n members and returns them.
func members(t *testing.T, ns, name string, n int) []api.ProvisionMember {
	t.Helper()
	var p api.Provision
	eventually(t, func() error {
		if err := get(t, ns, name, &p); err != nil {
			return err
		}
		if len(p.Status.Members) != n {
			return fmt.Errorf("members = %+v", p.Status.Members)
		}
		return nil
	})
	return p.Status.Members
}

// gone waits until all of the objects have been deleted.
func gone(t *testing.T, ns string, objs map[string]client.Object) {
	t.Helper()
	eventually(t, func() error {
		for name, o := range objs {
			if err := get(t, ns, name, o); !apierrors.IsNotFound(err) {
				return fmt.Errorf("%T %s: %v", o, name, err)
			}
		}
		return nil
	})
}

// A Provision of a pool creates a Machine for each replica, with the address of its Pod. Scaling in
// removes the newest member's Machine and VM. Deleting the Provision removes everything.
func TestProvisionOfAPool(t *testing.T) {
	ns := namespace(t)
	class := vmClass(t, "vm-"+ns)
	two := int32(2)
	create(t, "", class)
	create(t, ns, clusterObj("c"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil),
		&api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "w"}, Spec: api.ProvisionSpec{
			ClassRef: v1.LocalRef{Name: class.Name}, PoolRef: &v1.LocalRef{Name: "p"}, Replicas: &two}})
	ms := members(t, ns, "w", 2)
	for i, m := range ms {
		if !strings.HasPrefix(m.Name, "w-") {
			t.Fatalf("member name %s", m.Name)
		}
		launcher(t, ns, m.Name, fmt.Sprintf("10.244.0.%d", i+10))
	}
	for i, m := range ms {
		eventually(t, func() error {
			var machine v1.Machine
			if err := get(t, ns, m.Name, &machine); err != nil {
				return err
			}
			if want := fmt.Sprintf("10.244.0.%d", i+10); machine.Spec.Address != want || machine.Labels[api.LabelProvision] != "w" ||
				machine.Labels[v1.LabelCluster] != "c" {
				return fmt.Errorf("Machine %s: address %q, labels %v", m.Name, machine.Spec.Address, machine.Labels)
			}
			return nil
		})
	}
	var p api.Provision
	eventually(t, func() error {
		if err := get(t, ns, "w", &p); err != nil {
			return err
		}
		if len(p.Status.Inventory) != 4 || p.Status.Replicas != 2 {
			return fmt.Errorf("inventory %+v, replicas %d", p.Status.Inventory, p.Status.Replicas)
		}
		return ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonJoining, "0 of 2 members run")
	})

	one := int32(1)
	update(t, ns, "w", &api.Provision{}, func(p *api.Provision) { p.Spec.Replicas = &one })
	gone(t, ns, map[string]client.Object{ms[1].Name: &v1.Machine{}})
	gone(t, ns, map[string]client.Object{ms[1].Name: &corev1.ConfigMap{}})
	members(t, ns, "w", 1)

	if err := k8sClient.Delete(t.Context(), &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "w", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	gone(t, ns, map[string]client.Object{"w": &api.Provision{}})
	gone(t, ns, map[string]client.Object{ms[0].Name: &v1.Machine{}})
	gone(t, ns, map[string]client.Object{ms[0].Name: &corev1.ConfigMap{}})
}

// A deleted Provision must not remove an object that is not its own, here a ConfigMap that replaced
// the one it created. It reports the object and keeps its finalizer until someone deletes the
// object.
func TestProvisionRemovalWaitsOnAConflict(t *testing.T) {
	ns := namespace(t)
	class := vmClass(t, "vm-"+ns)
	one := int32(1)
	create(t, "", class)
	create(t, ns, clusterObj("c"), machineConfig("c", secretDoc("c")), pool("p", nil),
		&api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "w"}, Spec: api.ProvisionSpec{
			ClassRef: v1.LocalRef{Name: class.Name}, PoolRef: &v1.LocalRef{Name: "p"}, Replicas: &one}})
	vm := members(t, ns, "w", 1)[0].Name
	eventually(t, func() error {
		var p api.Provision
		if err := get(t, ns, "w", &p); err != nil {
			return err
		}
		if len(p.Status.Inventory) != 1 || p.Status.Inventory[0].UID == "" {
			return fmt.Errorf("inventory %+v", p.Status.Inventory)
		}
		return nil
	})
	// The controller may create the ConfigMap again between the delete and the create.
	var repl corev1.ConfigMap
	eventually(t, func() error {
		var made corev1.ConfigMap
		if err := get(t, ns, vm, &made); client.IgnoreNotFound(err) != nil {
			return err
		} else if err == nil {
			if err := k8sClient.Delete(t.Context(), &made); client.IgnoreNotFound(err) != nil {
				return err
			}
		}
		repl = corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: vm, Namespace: ns, Labels: made.Labels}}
		return k8sClient.Create(t.Context(), &repl)
	})

	if err := k8sClient.Delete(t.Context(), &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "w", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		var p api.Provision
		if err := get(t, ns, "w", &p); err != nil {
			return err
		}
		if err := ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonConflict, ""); err != nil {
			return err
		}
		if c := meta.FindStatusCondition(p.Status.Conditions, v1.ConditionReady); !strings.Contains(c.Message, "ConfigMap "+vm+" (it replaced") ||
			!strings.Contains(c.Message, "removal waits") {
			return fmt.Errorf("Ready message %q", c.Message)
		}
		return nil
	})
	if err := k8sClient.Delete(t.Context(), &repl); err != nil {
		t.Fatal(err)
	}
	gone(t, ns, map[string]client.Object{"w": &api.Provision{}})
}

// lbClass imitates service-lb: it creates a Service of type LoadBalancer and an Endpoint with its
// address.
func lbClass(t *testing.T, name string) *api.ProvisionClass {
	return &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: api.ProvisionClassSpec{
		Schema: jsonOf(t, map[string]any{"endpoint": "string | required=true"}),
		Resources: []api.ProvisionResource{
			{ID: "svc", Template: jsonOf(t, map[string]any{"apiVersion": "v1", "kind": "Service",
				"metadata": map[string]any{"name": "${schema.metadata.name}"},
				"spec":     map[string]any{"type": "LoadBalancer", "ports": []any{map[string]any{"name": "apiserver", "port": 6443}}}})},
			{ID: "endpoint", Template: jsonOf(t, map[string]any{"apiVersion": "fleet.chalkos.dev/v1alpha1", "kind": "Endpoint",
				"metadata": map[string]any{"name": "${schema.metadata.name}"},
				"spec": map[string]any{"clusterRef": map[string]any{"name": "${schema.spec.chalkos.cluster}"},
					"name": "${schema.spec.endpoint}", "addresses": []any{"${svc.status.loadBalancer.ingress[0].ip}"},
					"ports": []any{map[string]any{"name": "apiserver", "port": 6443}}}})},
		}}}
}

// endpointDoc is the document that the cluster's nodes get from lbClass's Endpoint.
const endpointDoc = "apiVersion: chalkos.dev/v1alpha1\nkind: Endpoint\nmetadata: {name: api}\n" +
	"spec: {addresses: [172.18.255.10], ports: [{name: apiserver, port: 6443}]}\n"

// A Provision of a cluster waits for its load balancer's address and then creates the Endpoint with
// it. The cluster's nodes get the Endpoint as a document. When the Provision is deleted, the
// Endpoint stays while the Cluster exists. The Cluster's members show which Provision created their
// Machine.
func TestProvisionOfAnEndpoint(t *testing.T) {
	ns := namespace(t)
	class := lbClass(t, "lb-"+ns)
	create(t, "", class)
	m := machineOf("n1", "p", v1.MachineSettings{Address: "10.0.0.1"})
	m.Labels = map[string]string{api.LabelProvision: "workers"}
	create(t, ns, clusterObj("c"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil), m)
	eventually(t, func() error {
		return desired(t, ns, "n1", version(t, secretDoc("a"), secretDoc("c")), controllers.ReasonNotObserved, "")
	})
	create(t, ns, &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "c-api"}, Spec: api.ProvisionSpec{
		ClassRef: v1.LocalRef{Name: class.Name}, ClusterRef: &v1.LocalRef{Name: "c"},
		Values: jsonOf(t, map[string]any{"endpoint": "api"})}})
	var svc corev1.Service
	eventually(t, func() error { return get(t, ns, "c-api", &svc) })
	eventually(t, func() error {
		var p api.Provision
		if err := get(t, ns, "c-api", &p); err != nil {
			return err
		}
		if !slices.Equal(p.Status.Pending, []string{"endpoint"}) {
			return fmt.Errorf("pending %v", p.Status.Pending)
		}
		return ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonPending, "waiting for endpoint")
	})
	svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{IP: "172.18.255.10"}}
	if err := k8sClient.Status().Update(t.Context(), &svc); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		var e v1.Endpoint
		if err := get(t, ns, "c-api", &e); err != nil {
			return err
		}
		if !slices.Equal(e.Spec.Addresses, []string{"172.18.255.10"}) || e.Spec.Name != "api" || e.Labels[v1.LabelCluster] != "c" {
			return fmt.Errorf("Endpoint %+v, labels %v", e.Spec, e.Labels)
		}
		var p api.Provision
		if err := get(t, ns, "c-api", &p); err != nil {
			return err
		}
		return ready(p.Status.Conditions, metav1.ConditionTrue, controllers.ReasonProvisioned, "")
	})
	// The Provision is Ready, so its next resync is an hour away. Removing its label from the
	// Endpoint does not change the generation, but must still trigger an evaluation that restores
	// the label.
	update(t, ns, "c-api", &v1.Endpoint{}, func(e *v1.Endpoint) { delete(e.Labels, api.LabelProvision) })
	eventually(t, func() error {
		var e v1.Endpoint
		if err := get(t, ns, "c-api", &e); err != nil {
			return err
		}
		if e.Labels[api.LabelProvision] != "c-api" {
			return fmt.Errorf("labels %v", e.Labels)
		}
		return nil
	})
	eventually(t, func() error {
		return desired(t, ns, "n1", version(t, endpointDoc, secretDoc("a"), secretDoc("c")), controllers.ReasonNotObserved, "")
	})
	eventually(t, func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		want := []v1.ClusterMember{{Name: "n1", Pool: "p", Provision: "workers", Address: "10.0.0.1"}}
		if !slices.Equal(c.Status.Members, want) {
			return fmt.Errorf("members = %+v", c.Status.Members)
		}
		return nil
	})

	if err := k8sClient.Delete(t.Context(), &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "c-api", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		var p api.Provision
		if err := get(t, ns, "c-api", &p); err != nil {
			return err
		}
		return ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonRemoving,
			"removing 2 objects; Endpoint c-api is part of Cluster c's config; delete the Cluster first")
	})
	if err := k8sClient.Delete(t.Context(), &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	gone(t, ns, map[string]client.Object{"c-api": &api.Provision{}})
	gone(t, ns, map[string]client.Object{"c-api": &v1.Endpoint{}})
}

// A Provision waits until its class is Ready.
func TestProvisionWaitsForItsClass(t *testing.T) {
	ns := namespace(t)
	create(t, ns, &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "x"}, Spec: api.ProvisionSpec{
		ClassRef: v1.LocalRef{Name: "missing-" + ns}, ClusterRef: &v1.LocalRef{Name: "c"}}})
	eventually(t, func() error {
		var p api.Provision
		if err := get(t, ns, "x", &p); err != nil {
			return err
		}
		return ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonClassNotReady, "")
	})
	create(t, "", lbClass(t, "missing-"+ns))
	eventually(t, func() error {
		var p api.Provision
		if err := get(t, ns, "x", &p); err != nil {
			return err
		}
		return ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonValuesInvalid, "")
	})
}

// When an object that a class reads through an externalRef changes, the class's Provisions are
// evaluated immediately. The resync is an hour away here. The class renders a ConfigMap from the
// phase of a labelled Pod.
func TestProvisionFollowsAWatchedRef(t *testing.T) {
	ns := namespace(t)
	class := &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: "phase-" + ns}, Spec: api.ProvisionClassSpec{
		Resources: []api.ProvisionResource{
			{ID: "pods", ExternalRef: &api.ExternalRef{APIVersion: "v1", Kind: "Pod", Metadata: api.ExternalRefMetadata{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "ref"}}}}},
			{ID: "phase", Template: jsonOf(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": "${schema.metadata.name}"}, "data": map[string]any{"phase": "${pods[0].status.phase}"}})},
		}}}
	create(t, "", class)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "ref", Labels: map[string]string{"app": "ref"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: "x"}}}}
	create(t, ns, pod)
	pod.Status.Phase = corev1.PodPending
	if err := k8sClient.Status().Update(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	create(t, ns, &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "x"}, Spec: api.ProvisionSpec{
		ClassRef: v1.LocalRef{Name: class.Name}, ClusterRef: &v1.LocalRef{Name: "c"}}})
	phase := func(want corev1.PodPhase) func() error {
		return func() error {
			var cm corev1.ConfigMap
			if err := get(t, ns, "x", &cm); err != nil {
				return err
			}
			if cm.Data["phase"] != string(want) {
				return fmt.Errorf("phase %q, want %q", cm.Data["phase"], want)
			}
			var p api.Provision
			if err := get(t, ns, "x", &p); err != nil {
				return err
			}
			return ready(p.Status.Conditions, metav1.ConditionTrue, controllers.ReasonProvisioned, "")
		}
	}
	eventually(t, phase(corev1.PodPending))

	pod.Status.Phase = corev1.PodRunning
	if err := k8sClient.Status().Update(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	eventually(t, phase(corev1.PodRunning))
}

// replaceClass renders a Machine without an address for each member, so that no node is read and
// the test can set the Machines' status itself. Members listed under replace in its values get a
// replace request from the class with the given reason.
func replaceClass(t *testing.T, name string) *api.ProvisionClass {
	members := []map[string]string{{"m": "${schema.spec.chalkos.members}"}}
	return &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: api.ProvisionClassSpec{
		Schema: jsonOf(t, map[string]any{"replace": "[]string", "reason": "string"}),
		Resources: []api.ProvisionResource{
			{ID: "machines", ForEach: members, Template: jsonOf(t, map[string]any{
				"apiVersion": "fleet.chalkos.dev/v1alpha1", "kind": "Machine",
				"metadata": map[string]any{"name": "${m.name}", "annotations": map[string]any{
					api.AnnotationReplaceRequested: "${m.name in schema.spec.replace ? schema.spec.reason : ''}"}},
				"spec": map[string]any{
					"clusterRef": map[string]any{"name": "${schema.spec.chalkos.cluster}"},
					"poolRef":    map[string]any{"name": "${schema.spec.chalkos.pool}"},
				}})},
		}}}
}

// replaceValues returns values for replaceClass that request the replacement of the members.
func replaceValues(t *testing.T, reason string, members ...string) *apiextensionsv1.JSON {
	return jsonOf(t, map[string]any{"replace": append([]string{}, members...), "reason": reason})
}

// setMachine changes the Machine's status and retries after a conflict.
func setMachine(t *testing.T, ns, name string, change func(*v1.Machine)) {
	t.Helper()
	eventually(t, func() error {
		var m v1.Machine
		if err := get(t, ns, name, &m); err != nil {
			return err
		}
		change(&m)
		return k8sClient.Status().Update(t.Context(), &m)
	})
}

// nodeRuns makes a Machine look as if its node is running and, if joined is set, has joined.
func nodeRuns(joined bool) func(*v1.Machine) {
	return func(m *v1.Machine) {
		m.Status.Phase = v1.MachineRunning
		if joined {
			meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: api.ConditionJoined, Status: metav1.ConditionTrue, Reason: "Joined", Message: "joined"})
		}
	}
}

// provisionHas waits until check succeeds for the Provision and returns it.
func provisionHas(t *testing.T, ns, name string, check func(p *api.Provision) error) *api.Provision {
	t.Helper()
	var p api.Provision
	eventually(t, func() error {
		if err := get(t, ns, name, &p); err != nil {
			return err
		}
		return check(&p)
	})
	return &p
}

// memberOf returns the member name, or an empty member.
func memberOf(p *api.Provision, name string) api.ProvisionMember {
	for _, m := range p.Status.Members {
		if m.Name == name {
			return m
		}
	}
	return api.ProvisionMember{}
}

// surgeOf returns the name of the member that replaces old, or "".
func surgeOf(p *api.Provision, old string) string {
	for _, m := range p.Status.Members {
		if m.Replaces == old {
			return m.Name
		}
	}
	return ""
}

// replacement checks the Machine's Replacement condition.
func replacement(t *testing.T, ns, name string, status metav1.ConditionStatus, reason, msg string) func() error {
	return func() error {
		return machine(t, ns, name, func(m *v1.Machine) error {
			c := meta.FindStatusCondition(m.Status.Conditions, api.ConditionReplacement)
			if c == nil || c.Status != status || c.Reason != reason || c.Message != msg {
				return fmt.Errorf("Replacement = %+v, want %s %s %q", c, status, reason, msg)
			}
			return nil
		})
	}
}

// A pool replaces one member at a time. The class requests two replacements. The second one waits
// until the first replacement has joined and the first member is being removed.
func TestProvisionReplacesOneMemberAtATime(t *testing.T) {
	ns := namespace(t)
	class := replaceClass(t, "replace-"+ns)
	three := int32(3)
	create(t, "", class)
	create(t, ns, clusterObj("c"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil),
		&api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "w"}, Spec: api.ProvisionSpec{
			ClassRef: v1.LocalRef{Name: class.Name}, PoolRef: &v1.LocalRef{Name: "p"}, Replicas: &three, Values: replaceValues(t, "")}})
	ms := members(t, ns, "w", 3)
	for _, m := range ms {
		setMachine(t, ns, m.Name, nodeRuns(true))
	}
	provisionHas(t, ns, "w", func(p *api.Provision) error {
		return ready(p.Status.Conditions, metav1.ConditionTrue, controllers.ReasonProvisioned, "")
	})
	b, c := ms[1].Name, ms[2].Name
	const reason = "evacuating from kind-worker2"
	update(t, ns, "w", &api.Provision{}, func(p *api.Provision) { p.Spec.Values = replaceValues(t, reason, b, c) })

	// Only one replacement starts, for the oldest member with a request.
	p := provisionHas(t, ns, "w", func(p *api.Provision) error {
		if surgeOf(p, b) == "" || memberOf(p, b).ReplaceReason != reason {
			return fmt.Errorf("members %+v", p.Status.Members)
		}
		return nil
	})
	d := surgeOf(p, b)
	if len(p.Status.Members) != 4 || surgeOf(p, c) != "" {
		t.Fatalf("members %+v", p.Status.Members)
	}
	eventually(t, replacement(t, ns, b, metav1.ConditionTrue, api.ReplacementSurging, d+" joins: "+reason))
	eventually(t, replacement(t, ns, c, metav1.ConditionTrue, api.ReplacementRequested, "waits: "+b+" is being replaced"))
	eventually(t, func() error { return eventSays(t, ns, "w", "Surge", d+" replaces "+b+": "+reason) })
	eventually(t, func() error { return eventSays(t, ns, b, "ReplaceRequested", reason) })

	// The replacement is running but has not joined, so b stays.
	setMachine(t, ns, d, nodeRuns(false))
	p = provisionHas(t, ns, "w", func(p *api.Provision) error {
		if memberOf(p, d).State != api.MemberRunning {
			return fmt.Errorf("members %+v", p.Status.Members)
		}
		return nil
	})
	if st := memberOf(p, b).State; st == api.MemberRemoving {
		t.Fatalf("%s removed before its replacement joined: %+v", b, p.Status.Members)
	}

	// The replacement has joined, so b is removed and c is replaced next.
	setMachine(t, ns, d, nodeRuns(true))
	p = provisionHas(t, ns, "w", func(p *api.Provision) error {
		if surgeOf(p, c) == "" {
			return fmt.Errorf("members %+v", p.Status.Members)
		}
		return nil
	})
	if st := memberOf(p, b).State; st != api.MemberRemoving && st != "" {
		t.Errorf("%s is %s, want Removing or gone", b, st)
	}
	e := surgeOf(p, c)
	eventually(t, func() error { return eventSays(t, ns, "w", "Replaced", d+" joined; "+b+" is removed") })
	gone(t, ns, map[string]client.Object{b: &v1.Machine{}})
	eventually(t, replacement(t, ns, c, metav1.ConditionTrue, api.ReplacementSurging, e+" joins: "+reason))
	provisionHas(t, ns, "w", func(p *api.Provision) error {
		return ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonReplacing, "replacing "+c+" ("+reason+"): "+e+" joins")
	})

	// The request disappears, for example because a VM restarted. A replacement that has started
	// must still complete.
	update(t, ns, "w", &api.Provision{}, func(p *api.Provision) { p.Spec.Values = replaceValues(t, "") })
	setMachine(t, ns, e, nodeRuns(true))
	provisionHas(t, ns, "w", func(p *api.Provision) error {
		if st := memberOf(p, c).State; st != api.MemberRemoving && st != "" {
			return fmt.Errorf("members %+v", p.Status.Members)
		}
		return nil
	})
	gone(t, ns, map[string]client.Object{c: &v1.Machine{}})
	provisionHas(t, ns, "w", func(p *api.Provision) error {
		if len(p.Status.Members) != 3 {
			return fmt.Errorf("members %+v", p.Status.Members)
		}
		return ready(p.Status.Conditions, metav1.ConditionTrue, controllers.ReasonProvisioned, "")
	})
}

// If a request is withdrawn before the replacement member exists, the replacement is cancelled. The
// Machine's Replacement condition disappears and no new member is added.
func TestProvisionReplaceRequestCancelled(t *testing.T) {
	ns := namespace(t)
	class := replaceClass(t, "cancel-"+ns)
	two := int32(2)
	create(t, "", class)
	create(t, ns, clusterObj("c"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil),
		&api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "w"}, Spec: api.ProvisionSpec{
			ClassRef: v1.LocalRef{Name: class.Name}, PoolRef: &v1.LocalRef{Name: "p"}, Replicas: &two, Values: replaceValues(t, "")}})
	ms := members(t, ns, "w", 2)
	a, b := ms[0].Name, ms[1].Name
	setMachine(t, ns, a, nodeRuns(true))
	setMachine(t, ns, b, nodeRuns(true))
	// Both are requested: a is replaced first, and b waits for it.
	update(t, ns, "w", &api.Provision{}, func(p *api.Provision) { p.Spec.Values = replaceValues(t, "maintenance", a, b) })
	eventually(t, replacement(t, ns, b, metav1.ConditionTrue, api.ReplacementRequested, "waits: "+a+" is being replaced"))
	update(t, ns, "w", &api.Provision{}, func(p *api.Provision) { p.Spec.Values = replaceValues(t, "maintenance", a) })
	eventually(t, func() error {
		return machine(t, ns, b, func(m *v1.Machine) error {
			if c := meta.FindStatusCondition(m.Status.Conditions, api.ConditionReplacement); c != nil {
				return fmt.Errorf("Replacement = %+v", c)
			}
			return nil
		})
	})
	p := provisionHas(t, ns, "w", func(*api.Provision) error { return nil })
	if surgeOf(p, b) != "" {
		t.Errorf("members %+v", p.Status.Members)
	}
}

// A replace request on a Machine that no Provision created only leads to a Replacement condition
// and one event.
func TestReplaceRequestOnAStaticMachine(t *testing.T) {
	ns := namespace(t)
	m := machineOf("n1", "p", v1.MachineSettings{})
	m.Annotations = map[string]string{api.AnnotationReplace: "true"}
	create(t, ns, clusterObj("c"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil), m)
	eventually(t, replacement(t, ns, "n1", metav1.ConditionFalse, api.ReplacementNotProvisioned, "no Provision made the machine; replace it by hand"))
	eventually(t, func() error { return eventSays(t, ns, "n1", "ReplaceIgnored", "requested with "+api.AnnotationReplace) })
}

// addressClass renders a Machine for each member with the address from its values.
func addressClass(t *testing.T, name string) *api.ProvisionClass {
	members := []map[string]string{{"m": "${schema.spec.chalkos.members}"}}
	return &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: api.ProvisionClassSpec{
		Schema: jsonOf(t, map[string]any{"address": "string"}),
		Resources: []api.ProvisionResource{
			{ID: "machines", ForEach: members, Template: jsonOf(t, map[string]any{
				"apiVersion": "fleet.chalkos.dev/v1alpha1", "kind": "Machine", "metadata": map[string]any{"name": "${m.name}"},
				"spec": map[string]any{
					"clusterRef": map[string]any{"name": "${schema.spec.chalkos.cluster}"},
					"poolRef":    map[string]any{"name": "${schema.spec.chalkos.pool}"},
					"address":    "${schema.spec.address}",
				}})},
		}}}
}

// If a class renders another address for an installed node, for example after a VM restart, the
// member is replaced. Its Machine keeps the old address, and a replacement member joins.
func TestAnAddressChangeReplacesTheMember(t *testing.T) {
	ns := namespace(t)
	class := addressClass(t, "address-"+ns)
	one := int32(1)
	create(t, "", class)
	create(t, ns, clusterObj("c"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil),
		&api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "w"}, Spec: api.ProvisionSpec{
			ClassRef: v1.LocalRef{Name: class.Name}, PoolRef: &v1.LocalRef{Name: "p"}, Replicas: &one,
			Values: jsonOf(t, map[string]any{"address": "10.200.1.5"})}})
	b := members(t, ns, "w", 1)[0].Name
	eventually(t, func() error {
		return machine(t, ns, b, func(m *v1.Machine) error {
			if m.Spec.Address != "10.200.1.5" {
				return fmt.Errorf("address %q", m.Spec.Address)
			}
			return nil
		})
	})
	setMachine(t, ns, b, func(m *v1.Machine) {
		if m.Status.OS == nil {
			m.Status.OS = &v1.MachineOS{}
		}
		m.Status.OS.RootHash = "sha256:installed"
	})
	update(t, ns, "w", &api.Provision{}, func(p *api.Provision) {
		p.Spec.Values = jsonOf(t, map[string]any{"address": "10.200.2.7"})
	})
	const reason = "address changed from 10.200.1.5 to 10.200.2.7"
	provisionHas(t, ns, "w", func(p *api.Provision) error {
		if memberOf(p, b).ReplaceReason != reason || surgeOf(p, b) == "" {
			return fmt.Errorf("members %+v", p.Status.Members)
		}
		return nil
	})
	eventually(t, func() error {
		return eventSays(t, ns, b, "AddressChanged", "the class renders 10.200.2.7 for the installed node at 10.200.1.5")
	})
	if err := machine(t, ns, b, func(m *v1.Machine) error {
		if m.Spec.Address != "10.200.1.5" {
			return fmt.Errorf("address %q", m.Spec.Address)
		}
		return nil
	}); err != nil {
		t.Error(err)
	}
}
