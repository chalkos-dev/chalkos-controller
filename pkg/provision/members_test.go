package provision_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
)

// names hands out n1, n2, …
func names() func() string {
	i := 0
	return func() string { i++; return fmt.Sprintf("n%d", i) }
}

func member(name string, state api.MemberState) api.ProvisionMember {
	return api.ProvisionMember{Name: name, State: state}
}

func TestMembers(t *testing.T) {
	running := provision.MachineState{Exists: true, Running: true}
	joining := provision.MachineState{Exists: true}
	for _, c := range []struct {
		name     string
		have     []api.ProvisionMember
		replicas int
		machines map[string]provision.MachineState
		gone     []string
		want     []api.ProvisionMember
	}{
		{name: "scale from nothing", replicas: 2,
			want: []api.ProvisionMember{member("n1", api.MemberPending), member("n2", api.MemberPending)}},
		{name: "states from Machines", replicas: 2,
			have:     []api.ProvisionMember{member("a", api.MemberPending), member("b", api.MemberPending)},
			machines: map[string]provision.MachineState{"a": running, "b": joining},
			want:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberJoining)}},
		{name: "scale in removes the newest", replicas: 1,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRunning)},
			machines: map[string]provision.MachineState{"a": running, "b": running},
			want:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRemoving)}},
		{name: "a removed member goes once its objects are gone", replicas: 1,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRemoving)},
			machines: map[string]provision.MachineState{"a": running}, gone: []string{"b"},
			want: []api.ProvisionMember{member("a", api.MemberRunning)}},
		{name: "a Machine deleted by hand is replaced", replicas: 1,
			have:     []api.ProvisionMember{member("a", api.MemberRunning)},
			machines: map[string]provision.MachineState{"a": {Exists: true, Deleting: true}},
			want:     []api.ProvisionMember{member("a", api.MemberRemoving), member("n1", api.MemberPending)}},
		{name: "replace joins first", replicas: 1,
			have:     []api.ProvisionMember{member("a", api.MemberRunning)},
			machines: map[string]provision.MachineState{"a": {Exists: true, Running: true, Replace: true}},
			want:     []api.ProvisionMember{member("a", api.MemberRunning), {Name: "n1", State: api.MemberPending, Replaces: "a"}}},
		{name: "replace removes once the new one runs", replicas: 1,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), {Name: "n1", State: api.MemberJoining, Replaces: "a"}},
			machines: map[string]provision.MachineState{"a": {Exists: true, Running: true, Replace: true}, "n1": running},
			want:     []api.ProvisionMember{member("a", api.MemberRemoving), {Name: "n1", State: api.MemberRunning, Replaces: "a"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			gone := func(n string) bool { return slices.Contains(c.gone, n) }
			got := provision.Members(c.have, c.replicas, c.machines, gone, names())
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("Members = %+v\nwant      %+v", got, c.want)
			}
		})
	}
}

// Active are the members the graph renders: all but those being removed.
func TestActive(t *testing.T) {
	got := provision.Active([]api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRemoving), member("c", api.MemberPending)})
	if want := []provision.Member{{Name: "a"}, {Name: "c"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Active = %v", got)
	}
}
