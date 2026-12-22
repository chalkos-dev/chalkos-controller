package provision_test

import (
	"reflect"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

func provisionOf(t *testing.T, values map[string]any) *api.Provision {
	return &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "workers", Namespace: "site"},
		Spec: api.ProvisionSpec{ClassRef: v1.LocalRef{Name: "nodes"}, PoolRef: &v1.LocalRef{Name: "w"}, Values: js(t, values)}}
}

var chalkos = provision.Chalkos{Cluster: "prod", Pool: "w", Members: []provision.Member{{Name: "workers-abcde"}}}

// The instance's spec has the class's defaults overlaid with the values, plus chalkos.
func TestInstance(t *testing.T) {
	u, err := provision.Instance(nodesClass(t), provisionOf(t, map[string]any{"zone": "a"}), chalkos)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"size": "small", "zone": "a", "chalkos": map[string]any{
		"cluster": "prod", "pool": "w", "members": []any{map[string]any{"name": "workers-abcde"}}}}
	if !reflect.DeepEqual(u.Object["spec"], want) {
		t.Errorf("spec = %#v", u.Object["spec"])
	}
	if u.GetName() != "workers" || u.GetNamespace() != "site" {
		t.Errorf("metadata = %s/%s", u.GetNamespace(), u.GetName())
	}
}

// Instance refuses a missing required value, a value the class does not declare, and the reserved
// key.
func TestInstanceRefuses(t *testing.T) {
	for want, values := range map[string]map[string]any{
		"values.zone: Required value":             {},
		`values.colour: the class "nodes" has no`: {"zone": "a", "colour": "red"},
		"values.chalkos is reserved":              {"zone": "a", "chalkos": map[string]any{}},
	} {
		_, err := provision.Instance(nodesClass(t), provisionOf(t, values), chalkos)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Instance(%v) = %v, want %q", values, err, want)
		}
	}
}

// A map value is accepted. Its keys must not be checked against properties, because a map has none.
func TestInstanceMapValue(t *testing.T) {
	class := nodesClass(t)
	class.Spec.Schema = js(t, map[string]any{"zone": "string | required=true", "nodeSelector": "map[string]string"})
	selector := map[string]any{"example.chalkos.dev/vm-pool": "big"}
	u, err := provision.Instance(class, provisionOf(t, map[string]any{"zone": "a", "nodeSelector": selector}), chalkos)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Object["spec"].(map[string]any)["nodeSelector"]; !reflect.DeepEqual(got, selector) {
		t.Errorf("nodeSelector = %#v", got)
	}
}
