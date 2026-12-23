// The comments // --8<-- mark the section the docs include.

package provision_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
)

// names returns a function that returns n1, n2 and so on.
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
	joined := provision.MachineState{Exists: true, Running: true, Joined: true}
	flagged := func(reason string) provision.MachineState {
		return provision.MachineState{Exists: true, Running: true, Replace: reason}
	}
	rr := func(name, reason string, st api.MemberState) api.ProvisionMember {
		return api.ProvisionMember{Name: name, State: st, ReplaceReason: reason}
	}
	surge := func(name, replaces string, st api.MemberState) api.ProvisionMember {
		return api.ProvisionMember{Name: name, State: st, Replaces: replaces}
	}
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
		// --8<-- [start:replace]
		{name: "replace joins first", replicas: 1,
			have:     []api.ProvisionMember{member("a", api.MemberRunning)},
			machines: map[string]provision.MachineState{"a": flagged("x")},
			want:     []api.ProvisionMember{rr("a", "x", api.MemberRunning), surge("n1", "a", api.MemberPending)}},
		{name: "replace removes once the new one joined", replicas: 1,
			have:     []api.ProvisionMember{rr("a", "x", api.MemberRunning), surge("n1", "a", api.MemberJoining)},
			machines: map[string]provision.MachineState{"a": flagged("x"), "n1": joined},
			want:     []api.ProvisionMember{rr("a", "x", api.MemberRemoving), surge("n1", "a", api.MemberRunning)}},
		{name: "replace does not remove while the new one only runs", replicas: 1,
			have:     []api.ProvisionMember{rr("a", "x", api.MemberRunning), surge("n1", "a", api.MemberJoining)},
			machines: map[string]provision.MachineState{"a": flagged("x"), "n1": running},
			want:     []api.ProvisionMember{rr("a", "x", api.MemberRunning), surge("n1", "a", api.MemberRunning)}},
		// --8<-- [end:replace]
		{name: "one surge per pool", replicas: 3,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRunning), member("c", api.MemberRunning)},
			machines: map[string]provision.MachineState{"a": running, "b": flagged("x"), "c": flagged("x")},
			want: []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), member("c", api.MemberRunning),
				surge("n1", "b", api.MemberPending)}},
		{name: "second waits until the first joined", replicas: 3,
			have: []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), member("c", api.MemberRunning),
				surge("d", "b", api.MemberJoining)},
			machines: map[string]provision.MachineState{"a": running, "b": flagged("x"), "c": flagged("y"), "d": joined},
			want: []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRemoving), rr("c", "y", api.MemberRunning),
				surge("d", "b", api.MemberRunning), surge("n1", "c", api.MemberPending)}},
		{name: "not before joined", replicas: 2,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), surge("d", "b", api.MemberJoining)},
			machines: map[string]provision.MachineState{"a": running, "b": running, "d": running},
			want:     []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), surge("d", "b", api.MemberRunning)}},
		{name: "request vanished before the surge", replicas: 2,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRunning)},
			machines: map[string]provision.MachineState{"a": running, "b": running},
			want:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRunning)}},
		// When a VM restarts, the class no longer renders the request. A replacement that has
		// started must still complete.
		{name: "request vanished after the surge", replicas: 2,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), surge("d", "b", api.MemberPending)},
			machines: map[string]provision.MachineState{"a": running, "b": running, "d": joining},
			want:     []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), surge("d", "b", api.MemberJoining)}},
		{name: "a started replacement completes after its request cleared", replicas: 2,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), surge("d", "b", api.MemberJoining)},
			machines: map[string]provision.MachineState{"a": running, "b": running, "d": joined},
			want:     []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRemoving), surge("d", "b", api.MemberRunning)}},
		{name: "scale-down prefers flagged", replicas: 2,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRunning), member("c", api.MemberRunning)},
			machines: map[string]provision.MachineState{"a": running, "b": flagged("x"), "c": running},
			want:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRemoving), member("c", api.MemberRunning)}},
		{name: "scale-down during a surge", replicas: 2,
			have: []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), member("c", api.MemberRunning),
				surge("d", "b", api.MemberJoining)},
			machines: map[string]provision.MachineState{"a": running, "b": running, "c": running, "d": joining},
			want: []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRemoving), member("c", api.MemberRunning),
				surge("d", "b", api.MemberRemoving)}},
		{name: "surge deleted by hand", replicas: 2,
			have:     []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), surge("d", "b", api.MemberJoining)},
			machines: map[string]provision.MachineState{"a": running, "b": running, "d": {Exists: true, Deleting: true}},
			want: []api.ProvisionMember{member("a", api.MemberRunning), rr("b", "x", api.MemberRunning), surge("d", "b", api.MemberRemoving),
				surge("n1", "b", api.MemberPending)}},
		{name: "true is a reason", replicas: 1,
			have:     []api.ProvisionMember{member("a", api.MemberRunning)},
			machines: map[string]provision.MachineState{"a": flagged("requested with fleet.chalkos.dev/replace")},
			want:     []api.ProvisionMember{rr("a", "requested with fleet.chalkos.dev/replace", api.MemberRunning), surge("n1", "a", api.MemberPending)}},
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

// Active returns all members that are not being removed.
func TestActive(t *testing.T) {
	got := provision.Active([]api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRemoving), member("c", api.MemberPending)})
	if want := []provision.Member{{Name: "a"}, {Name: "c"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Active = %v", got)
	}
}
