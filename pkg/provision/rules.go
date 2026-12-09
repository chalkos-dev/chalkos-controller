package provision

import (
	"fmt"
	"slices"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// membersPath is the list a class's Machines iterate, membersExpr the forEach expression of it.
const (
	membersPath = "schema.spec.chalkos.members"
	membersExpr = "${" + membersPath + "}"
)

// machineRules checks the resources that make Machines: each iterates the members with one
// forEach variable and names its Machine after the member, so the controller owns every name.
func machineRules(class *api.ProvisionClass, machines []string) error {
	for _, r := range class.Spec.Resources {
		if !slices.Contains(machines, r.ID) {
			continue
		}
		if len(r.ForEach) != 1 || len(r.ForEach[0]) != 1 {
			return fmt.Errorf("resource %s makes Machines, so it must iterate %s with one forEach variable", r.ID, membersPath)
		}
		var variable string
		for k, expr := range r.ForEach[0] {
			if expr != membersExpr {
				return fmt.Errorf("resource %s makes Machines, so it must iterate %s", r.ID, membersPath)
			}
			variable = k
		}
		tpl, err := decodeObject(r.Template)
		if err != nil {
			return fmt.Errorf("resource %s: %w", r.ID, err)
		}
		md, _ := tpl["metadata"].(map[string]any)
		if want := "${" + variable + ".name}"; md["name"] != want {
			return fmt.Errorf("resource %s makes Machines, so each must be named %q, its member's name", r.ID, want)
		}
	}
	return nil
}
