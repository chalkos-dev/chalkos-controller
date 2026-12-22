package provision

import (
	"fmt"
	"slices"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// membersPath is the list that a class's Machines must iterate. membersExpr is the matching forEach
// expression.
const (
	membersPath = "schema.spec.chalkos.members"
	membersExpr = "${" + membersPath + "}"
)

// machineRules checks the resources that create Machines. Each must iterate the members with one
// forEach variable and name its Machine after the member. This way the controller chooses every
// name.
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
