package provision

import (
	"cmp"
	"slices"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// MachineState is the part of a member's Machine that Members uses.
type MachineState struct {
	// Exists: the Machine exists.
	Exists bool
	// Deleting: the Machine is being deleted, but not because the controller removes its member.
	Deleting bool
	// Running: the Machine's phase is Running.
	Running bool
	// Joined: the Machine's Joined condition is True.
	Joined bool
	// Replace is the reason of the Machine's replace request, from AnnotationReplace or
	// AnnotationReplaceRequested. It is empty if there is no request.
	Replace string
}

// Member is a member as a class sees it.
type Member struct {
	Name string `json:"name"`
}

// Members moves the members of a Provision one step closer to replicas. have is sorted oldest
// first.
//
//   - Each member's state follows its Machine.
//   - If a member's Machine was deleted by hand or disappeared, the member is removed. The replica
//     count then adds a new one.
//   - If there are more members than replicas, flagged members are removed first. Members that do not
//     run come next, newest first, and then the newest.
//   - A member is flagged if its Machine has a replace request or if it has a ReplaceReason. It gets a
//     replacement and is removed once the replacement has joined. A Provision replaces one member at a
//     time.
//   - Missing replicas are added with names from newName.
//   - A removed member is dropped once gone says that its objects are gone.
//
// While the old member is still active, its replacement is a surge and does not count as a replica.
// When the surge is added, the reason of the request is saved in ReplaceReason. From then on the
// replacement completes even if the request is withdrawn. A request that is withdrawn earlier has
// no effect.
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
	// Scale down first, so a flagged member beyond replicas is removed without a surge.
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
	// Handle flagged members, oldest first. A surge that is added here is never flagged itself.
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
			// Wait for the surge to join.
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

// scaleDownPick returns the counted member to remove first. Flagged members come first, oldest
// first. Members that do not run come next, newest first, and then the newest member.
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

// Active returns the members the graph renders: all members that are not being removed.
func Active(members []api.ProvisionMember) []Member {
	var out []Member
	for _, m := range members {
		if m.State != api.MemberRemoving {
			out = append(out, Member{Name: m.Name})
		}
	}
	return out
}
