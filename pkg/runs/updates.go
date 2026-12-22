package runs

import (
	"cmp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
)

// Updates returns each node's progress in the run, for its Machine's status.update. That is the
// node's record in the last stage in which it got past Pending, or in its first stage. A record
// that only holds a token has no nodes.
func Updates(rec *engine.Record) map[string]v1.MachineUpdate {
	out := map[string]v1.MachineUpdate{}
	if rec == nil || rec.ID == "" {
		return out
	}
	for _, st := range rec.Plan {
		for name, nr := range st.Nodes {
			if nr == nil {
				continue
			}
			if _, seen := out[name]; seen && nr.State == engine.Pending {
				continue
			}
			u := v1.MachineUpdate{Run: rec.ID, Delivery: cmp.Or(nr.Delivery, st.Delivery), State: string(nr.State), Step: nr.Step, Error: nr.Error}
			if !nr.Dispatched.IsZero() {
				t := metav1.NewTime(nr.Dispatched)
				u.Dispatched = &t
			}
			out[name] = u
		}
	}
	return out
}

// Active reports whether a node in the state is being changed: its Machine is Updating.
func Active(state string) bool {
	switch engine.NodeState(state) {
	case "", engine.Pending, engine.Done, engine.FellBack, engine.NodeFailed:
		return false
	}
	return true
}
