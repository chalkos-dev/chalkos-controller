// The comments // --8<-- mark the section the docs include.

package provision

import (
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

func machineClass(forEach []map[string]string, name string) *api.ProvisionClass {
	tpl := `{"apiVersion": "fleet.chalkos.dev/v1alpha1", "kind": "Machine", "metadata": {"name": "` + name + `"}}`
	return &api.ProvisionClass{Spec: api.ProvisionClassSpec{Resources: []api.ProvisionResource{
		{ID: "machines", ForEach: forEach, Template: &apiextensionsv1.JSON{Raw: []byte(tpl)}},
	}}}
}

// A class's Machines must iterate the members and use their names, so that the controller chooses
// the names.
func TestMachineRules(t *testing.T) {
	members := []map[string]string{{"m": "${schema.spec.chalkos.members}"}}
	for _, c := range []struct {
		class *api.ProvisionClass
		want  string
	}{
		// --8<-- [start:cases]
		{machineClass(members, "${m.name}"), ""},
		{machineClass(nil, "fixed"), "iterate schema.spec.chalkos.members"},
		{machineClass([]map[string]string{{"m": "${schema.spec.names}"}}, "${m.name}"), "iterate schema.spec.chalkos.members"},
		{machineClass(members, "${m.name}-x"), `be named "${m.name}"`},
		// --8<-- [end:cases]
	} {
		err := machineRules(c.class, []string{"machines"})
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("machineRules = %v, want %q", err, c.want)
		}
	}
}
