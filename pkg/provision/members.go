package provision

import (
	"slices"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// MachineState is what Members needs to know of a member's Machine.
type MachineState struct {
	// Exists: the Machine exists.
	Exists bool
	// Deleting: the Machine is being deleted, and not by the controller's removal of its member.
	Deleting bool
	// Running: the Machine's phase is Running.
	Running bool
	// Replace: the Machine carries the annotation fleet.chalkos.dev/replace=true.
	Replace bool
}

// Member is a member as a class reads it.
type Member struct {
	Name string `json:"name"`
}

// Members takes one step from the members a Provision has toward replicas, oldest first:
//
//   - each member's state follows its Machine;
//   - a member whose Machine was deleted by hand, or vanished after it existed, is removed, and
//     the replica count brings a new one;
//   - a member whose Machine asks to be replaced gets a replacement first, and is removed once
//     the replacement runs;
//   - missing replicas are appended with names from newName, the newest beyond replicas are
//     removed;
//   - a removed member is dropped once gone says its objects are gone.
//
// A replacement whose member is still active is a surge and counts for no replica.
func Members(have []api.ProvisionMember, replicas int, machines map[string]MachineState, gone func(string) bool, newName func() string) []api.ProvisionMember {
	out := slices.Clone(have)
	for i := range out {
		m := &out[i]
		if m.State == api.MemberRemoving {
			continue
		}
		st := machines[m.Name]
		switch {
		case st.Deleting || (!st.Exists && m.State != api.MemberPending):
			m.State = api.MemberRemoving
		case st.Running:
			m.State = api.MemberRunning
		case st.Exists:
			m.State = api.MemberJoining
		default:
			m.State = api.MemberPending
		}
	}
	// Replacements: join first, then remove the member they replace.
	for i := range out {
		if out[i].State == api.MemberRemoving || !machines[out[i].Name].Replace {
			continue
		}
		r := slices.IndexFunc(out, func(o api.ProvisionMember) bool { return o.Replaces == out[i].Name })
		switch {
		case r < 0:
			out = append(out, api.ProvisionMember{Name: newName(), State: api.MemberPending, Replaces: out[i].Name})
		case out[r].State == api.MemberRunning:
			out[i].State = api.MemberRemoving
		}
	}
	active := func(name string) bool {
		i := slices.IndexFunc(out, func(o api.ProvisionMember) bool { return o.Name == name })
		return i >= 0 && out[i].State != api.MemberRemoving
	}
	counted := func() []int {
		var idx []int
		for i, m := range out {
			if m.State != api.MemberRemoving && (m.Replaces == "" || !active(m.Replaces)) {
				idx = append(idx, i)
			}
		}
		return idx
	}
	for len(counted()) < replicas {
		out = append(out, api.ProvisionMember{Name: newName(), State: api.MemberPending})
	}
	for c := counted(); len(c) > replicas; c = counted() {
		out[c[len(c)-1]].State = api.MemberRemoving
	}
	return slices.DeleteFunc(out, func(m api.ProvisionMember) bool {
		return m.State == api.MemberRemoving && gone(m.Name)
	})
}

// Active are the members the graph renders: every member not being removed.
func Active(members []api.ProvisionMember) []Member {
	var out []Member
	for _, m := range members {
		if m.State != api.MemberRemoving {
			out = append(out, Member{Name: m.Name})
		}
	}
	return out
}
