package provision

import (
	"cmp"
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
	// Joined: the Machine's Joined condition is True.
	Joined bool
	// Replace is the reason of the replace request the Machine carries, from AnnotationReplace or
	// AnnotationReplaceRequested; "" for none.
	Replace string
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
//   - beyond replicas, flagged members are removed first, then members that do not run, newest
//     first, then the newest;
//   - a flagged member, one whose Machine carries a replace request or that has a ReplaceReason,
//     gets a replacement member, one per Provision at a time, and is removed once its
//     replacement joined;
//   - missing replicas are appended with names from newName;
//   - a removed member is dropped once gone says its objects are gone.
//
// A replacement whose member is still active is a surge and counts for no replica. The request's
// reason is recorded in ReplaceReason when the surge is appended; from then on the replacement
// completes whether the request stands or not. A request that clears before its surge exists
// cancels it.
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
	// Scale-down goes first, so a flagged member beyond replicas is removed without a surge.
	for c := counted(); len(c) > replicas; c = counted() {
		out[scaleDownPick(out, c, machines)].State = api.MemberRemoving
	}
	replacement := func(name string) int {
		return slices.IndexFunc(out, func(o api.ProvisionMember) bool { return o.Replaces == name && o.State != api.MemberRemoving })
	}
	liveSurge := func() bool {
		return slices.ContainsFunc(out, func(o api.ProvisionMember) bool {
			return o.Replaces != "" && o.State != api.MemberRemoving && active(o.Replaces)
		})
	}
	// Flagged members, oldest first; a surge appended here is never flagged itself.
	for i := range out {
		if out[i].State == api.MemberRemoving {
			continue
		}
		reason := cmp.Or(out[i].ReplaceReason, machines[out[i].Name].Replace)
		if reason == "" {
			continue
		}
		switch r := replacement(out[i].Name); {
		case r >= 0 && out[r].State == api.MemberRunning && machines[out[r].Name].Joined:
			out[i].State = api.MemberRemoving
		case r >= 0:
			// The surge joins.
		case !liveSurge():
			out[i].ReplaceReason = reason
			out = append(out, api.ProvisionMember{Name: newName(), State: api.MemberPending, Replaces: out[i].Name})
		}
	}
	for len(counted()) < replicas {
		out = append(out, api.ProvisionMember{Name: newName(), State: api.MemberPending})
	}
	return slices.DeleteFunc(out, func(m api.ProvisionMember) bool {
		return m.State == api.MemberRemoving && gone(m.Name)
	})
}

// scaleDownPick is the counted member scale-down removes first: a flagged one, oldest first;
// then one that does not run, newest first; then the newest.
func scaleDownPick(out []api.ProvisionMember, counted []int, machines map[string]MachineState) int {
	for _, i := range counted {
		if out[i].ReplaceReason != "" || machines[out[i].Name].Replace != "" {
			return i
		}
	}
	for _, i := range slices.Backward(counted) {
		if out[i].State != api.MemberRunning {
			return i
		}
	}
	return counted[len(counted)-1]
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
