package provision_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	testk8s "github.com/kubernetes-sigs/kro/pkg/testutil/k8s"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/restmapper"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
)

// engine returns an Engine whose compiler knows KRO's test schemas, including ConfigMap and Pod.
func engine(t *testing.T) *provision.Engine {
	t.Helper()
	res, disco := testk8s.NewFakeResolver()
	return provision.NewEngine(compiler.NewCompilerWithDependencies(res, restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(disco))))
}

func js(t *testing.T, v any) *apiextensionsv1.JSON {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return &apiextensionsv1.JSON{Raw: raw}
}

// nodesClass creates a ConfigMap per member, and one ConfigMap with the address of every member. It
// reads the addresses from the Pods labelled with the members' names.
func nodesClass(t *testing.T) *api.ProvisionClass {
	return &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: "nodes"}, Spec: api.ProvisionClassSpec{
		Schema: js(t, map[string]any{"size": "string | default=small", "zone": "string | required=true"}),
		Resources: []api.ProvisionResource{
			{ID: "vms", ForEach: []map[string]string{{"m": "${schema.spec.chalkos.members}"}}, Template: js(t, map[string]any{
				"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": "${m.name}", "labels": map[string]any{"pool": "${schema.spec.chalkos.pool}"}},
				"data":     map[string]any{"size": "${schema.spec.size}", "zone": "${schema.spec.zone}"},
			})},
			{ID: "pods", ExternalRef: &api.ExternalRef{APIVersion: "v1", Kind: "Pod", Metadata: api.ExternalRefMetadata{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "${schema.spec.chalkos.pool}"}}}}},
			{ID: "addresses", ForEach: []map[string]string{{"m": "${schema.spec.chalkos.members}"}}, Template: js(t, map[string]any{
				"apiVersion": "v1", "kind": "ConfigMap",
				"metadata": map[string]any{"name": "${m.name}-address"},
				"data":     map[string]any{"address": "${pods.filter(p, 'machine' in p.metadata.labels && p.metadata.labels['machine'] == m.name && p.status.phase == 'Running')[0].status.podIP}"},
			})},
		},
	}}
}

// Check compiles a class and lists its resources in dependency order.
func TestCheck(t *testing.T) {
	got, err := engine(t).Check(nodesClass(t))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, n := range got.Nodes {
		ids = append(ids, n.ID)
	}
	if want := "vms pods addresses"; fmt.Sprint(ids) != "["+want+"]" {
		t.Errorf("nodes = %v, want [%s]", ids, want)
	}
	if len(got.Outputs) != 0 {
		t.Errorf("outputs = %v, want none", got.Outputs)
	}
}

// A class must not declare the reserved key chalkos or types that start with it.
func TestCheckRefusesReservedKeys(t *testing.T) {
	c := nodesClass(t)
	c.Spec.Schema = js(t, map[string]any{"chalkos": "string"})
	if _, err := engine(t).Check(c); err == nil || !strings.Contains(err.Error(), "schema.chalkos is reserved") {
		t.Errorf("Check = %v", err)
	}
	c = nodesClass(t)
	c.Spec.Types = js(t, map[string]any{"chalkosNode": map[string]any{"a": "string"}})
	if _, err := engine(t).Check(c); err == nil || !strings.Contains(err.Error(), "types.chalkosNode") {
		t.Errorf("Check = %v", err)
	}
}

// A template that sets a namespace is refused, because every object is in the Provision's
// namespace.
func TestCheckRefusesNamespaces(t *testing.T) {
	c := nodesClass(t)
	c.Spec.Resources[0].Template = js(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "x", "namespace": "kube-system"}})
	if _, err := engine(t).Check(c); err == nil || !strings.Contains(err.Error(), "resource vms names a namespace") {
		t.Errorf("Check = %v", err)
	}
}

// An externalRef must not read Secrets, by name or by label. The controller may get every Secret of
// the namespace, and a class could copy the value into any object. A class may still make a Secret.
func TestCheckRefusesToReadSecrets(t *testing.T) {
	for name, meta := range map[string]api.ExternalRefMetadata{
		"by name":  {Name: "${schema.spec.chalkos.cluster}-secrets"},
		"by label": {Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"pool": "w"}}},
	} {
		c := nodesClass(t)
		c.Spec.Resources = append(c.Spec.Resources, api.ProvisionResource{ID: "store",
			ExternalRef: &api.ExternalRef{APIVersion: "v1", Kind: "Secret", Metadata: meta}})
		if _, err := liveEngine(t).Check(c); err == nil || !strings.Contains(err.Error(), "resource store: an externalRef reads no Secret") {
			t.Errorf("%s: Check = %v", name, err)
		}
	}
	c := nodesClass(t)
	c.Spec.Resources = append(c.Spec.Resources, api.ProvisionResource{ID: "userdata", Template: js(t, map[string]any{
		"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "userdata"},
		"stringData": map[string]any{"zone": "${schema.spec.zone}"}})})
	if _, err := liveEngine(t).Check(c); err != nil {
		t.Errorf("a template of a Secret: Check = %v", err)
	}
}
