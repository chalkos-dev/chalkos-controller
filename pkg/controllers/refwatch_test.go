package controllers

import (
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// classOf is a class of the name whose resources are externalRefs of the refs.
func classOf(name string, refs ...api.ExternalRef) api.ProvisionClass {
	c := api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: name}}
	for _, r := range refs {
		c.Spec.Resources = append(c.Spec.Resources, api.ProvisionResource{ID: "r", ExternalRef: &r})
	}
	return c
}

func podRef(meta api.ExternalRefMetadata) api.ExternalRef {
	return api.ExternalRef{APIVersion: "v1", Kind: "Pod", Metadata: meta}
}

func selector(labels map[string]string) *metav1.LabelSelector {
	return &metav1.LabelSelector{MatchLabels: labels}
}

func prov(ns, name, class string) api.Provision {
	return api.Provision{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Spec: api.ProvisionSpec{ClassRef: v1.LocalRef{Name: class}}}
}

func requests(ns string, names ...string) []reconcile.Request {
	var out []reconcile.Request
	for _, n := range names {
		out = append(out, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: ns, Name: n}})
	}
	return out
}

// refTargets maps a changed object to the Provisions of its namespace whose class reads its kind:
// a fixed name must match, a selector without ${} must match its labels, anything else enqueues
// every Provision of the class.
func TestRefTargets(t *testing.T) {
	pods := schema.GroupVersionKind{Version: "v1", Kind: "Pod"}
	classes := []api.ProvisionClass{
		classOf("named", podRef(api.ExternalRefMetadata{Name: "lb"})),
		classOf("selected", podRef(api.ExternalRefMetadata{Selector: selector(map[string]string{"app": "x"})})),
		classOf("expression", podRef(api.ExternalRefMetadata{Selector: &metav1.LabelSelector{
			MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "app", Operator: metav1.LabelSelectorOpIn, Values: []string{"x", "y"}}}}})),
		classOf("dynamicName", podRef(api.ExternalRefMetadata{Name: "${schema.metadata.name}-lb"})),
		classOf("dynamicSelector", podRef(api.ExternalRefMetadata{Selector: selector(map[string]string{"pool": "${schema.spec.chalkos.pool}"})})),
		classOf("services", api.ExternalRef{APIVersion: "v1", Kind: "Service", Metadata: api.ExternalRefMetadata{Name: "${schema.metadata.name}"}}),
	}
	provisions := []api.Provision{
		prov("ns", "a", "named"), prov("ns", "b", "selected"), prov("ns", "c", "expression"),
		prov("ns", "d", "dynamicName"), prov("ns", "e", "dynamicSelector"), prov("ns", "f", "services"),
		prov("ns", "g", "missing"), prov("other", "h", "dynamicName"),
	}
	for _, tt := range []struct {
		name   string
		labels map[string]string
		want   []reconcile.Request
	}{
		{"p1", map[string]string{"app": "x"}, requests("ns", "b", "c", "d", "e")},
		{"lb", map[string]string{"app": "z"}, requests("ns", "a", "d", "e")},
		{"p2", nil, requests("ns", "d", "e")},
	} {
		obj := &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: tt.name, Labels: tt.labels}}
		if got := refTargets(pods, obj, classes, provisions); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("refTargets(%s %v) = %v, want %v", tt.name, tt.labels, got, tt.want)
		}
	}
}

// refKinds are the kinds of a class's externalRefs, each once.
func TestRefKinds(t *testing.T) {
	c := classOf("c", podRef(api.ExternalRefMetadata{Name: "a"}), podRef(api.ExternalRefMetadata{Name: "b"}),
		api.ExternalRef{APIVersion: "kubevirt.io/v1", Kind: "VirtualMachineInstance"})
	c.Spec.Resources = append(c.Spec.Resources, api.ProvisionResource{ID: "t"})
	want := []schema.GroupVersionKind{{Version: "v1", Kind: "Pod"}, {Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachineInstance"}}
	if got := refKinds(&c); !reflect.DeepEqual(got, want) {
		t.Errorf("refKinds = %v, want %v", got, want)
	}
}
