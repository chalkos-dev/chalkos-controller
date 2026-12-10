package ops

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// Recorded is the rotation the cluster's store records.
type Recorded struct {
	// Target is <cluster>/<name>.
	Target, Phase string
	Begun         time.Time
}

// State is what Decide decides from.
type State struct {
	Op Op
	// Others are the other Operations of the Op's cluster.
	Others []Op
	// Recorded is the rotation the cluster's store records, for a rotation; nil without one, and
	// for every other kind.
	Recorded *Recorded
	// OutputsCurrent is set, for a rotation at an Outputs guard, once every output the guard
	// lists is current or no longer tracked: the rotation steps again at once.
	OutputsCurrent bool
	// Active is set while a job of the Operation runs.
	Active bool
	// Paused is set while the Operation's cluster is paused: no job of it starts, and a job that
	// runs goes on.
	Paused bool
	// Now is the time of the decision; RetryAfter how long a failed attempt waits.
	Now        time.Time
	RetryAfter time.Duration
}

// Action is what Decide asks of the controller.
type Action string

const (
	// Nothing changes now; a change of the Operation or of another one brings the next decision.
	Nothing Action = "Nothing"
	// Start starts the Operation's job.
	Start Action = "Start"
	// Refresh starts the job that runs a succeeded run Operation again for its stale outputs.
	Refresh Action = "Refresh"
	// Wait looks again after the decision's After.
	Wait Action = "Wait"
	// End ends the Operation in the decision's phase without a job.
	End Action = "End"
)

// Decision is what the controller does about an Operation, and the phase and conditions it shows
// meanwhile.
type Decision struct {
	Action          Action
	Phase           v1.OperationPhase
	Reason, Message string
	After           time.Duration
	// Begin, for Start of a rotation, begins a new rotation; false goes on with the one the store
	// records.
	Begin bool
	// Stale and StaleMessage, when Stale is set, are the reason and message of the Stale
	// condition to write; empty leaves it as it is.
	Stale, StaleMessage string
}

// Decide decides what the controller does about an Operation:
//
//   - An Operation that ended stays as it is, but a run Operation whose outputs went stale is
//     refreshed once no older Operation wants the Lease, and a failed refresh waits RetryAfter.
//   - One whose job runs goes on.
//   - Nothing starts while the Operation's cluster is paused, a refresh neither.
//   - The oldest unfinished Operation that rotates a target owns its rotation: a younger one of the
//     same target waits for it. A rotation waits while the store records a rotation of another
//     target. It goes on with a recorded rotation of its target, its own or one chalkctl began.
//     One that began and whose rotation the store no longer records has ended.
//   - A rotation at its finish guards waits until the earliest Until of a Time guard, and
//     rotation.GuardRequeue after the guards were last asked for any other. spec.rotate.finishNow
//     passes the overridable guards, and an Outputs guard passes once OutputsCurrent.
//   - An Operation whose last attempt failed waits RetryAfter since.
//   - The oldest Operation of the cluster that wants its Lease goes first.
//   - Otherwise the Operation starts: Pending until its job holds the cluster's Lease.
func Decide(s State) Decision {
	o := s.Op
	if o.Ended() {
		return decideEnded(s)
	}
	if s.Active {
		return Decision{Action: Nothing, Phase: v1.OperationRunning, Reason: ReasonRunning, Message: Describe(o.Spec) + " runs"}
	}
	if s.Paused {
		return Decision{Action: Nothing, Phase: cmp.Or(o.Status.Phase, v1.OperationPending), Reason: ReasonClusterPaused,
			Message: fmt.Sprintf("the cluster %s is paused, so the controller starts nothing of the Operation; unpause it to go on", o.Spec.ClusterRef.Name)}
	}
	begin := false
	if o.Spec.Rotate != nil {
		if d, ok := decideRotation(s); ok {
			return d
		}
		begin = s.Recorded == nil
	}
	if r := o.Status.Retry; r != nil {
		if wait := r.At.Add(s.RetryAfter).Sub(s.Now); wait > 0 {
			return Decision{Action: Wait, After: wait, Phase: v1.OperationPaused, Reason: ReasonRetryWait,
				Message: fmt.Sprintf("the last attempt failed: %s; the controller tries again at %s", r.Error, s.Now.Add(wait).UTC().Round(time.Second).Format(time.RFC3339))}
		}
	}
	cluster := o.Spec.ClusterRef.Name
	if first := firstBefore(s.Others, o); first != nil {
		return Decision{Action: Nothing, Phase: v1.OperationPending, Reason: ReasonQueued,
			Message: fmt.Sprintf("Operation %s goes first on %s", first.Name, cluster)}
	}
	return Decision{Action: Start, Phase: v1.OperationPending, Reason: ReasonQueued, Begin: begin,
		Message: "waiting for the Lease of " + cluster}
}

// decideEnded is Decide's part about an Operation that ended: it stays as it is, unless it is a
// run Operation that succeeded and whose outputs a rotation made stale. A refresh that a restart
// cut short, Refreshing without a job, is refreshed again.
func decideEnded(s State) Decision {
	o := s.Op
	stay := Decision{Action: Nothing, Phase: o.Status.Phase, Reason: o.Reason}
	if s.Active || o.Spec.Run == nil || o.Status.Phase != v1.OperationSucceeded ||
		!slices.Contains([]string{ReasonMaterialsChanged, ReasonRefreshing, ReasonRefreshFailed}, o.Stale) {
		return stay
	}
	if r := o.Status.Retry; r != nil && o.Stale == ReasonRefreshFailed {
		if wait := r.At.Add(s.RetryAfter).Sub(s.Now); wait > 0 {
			stay.Action, stay.After = Wait, wait
			return stay
		}
	}
	cluster := o.Spec.ClusterRef.Name
	if s.Paused {
		stay.Stale, stay.StaleMessage = ReasonMaterialsChanged, "the refresh waits: the cluster "+cluster+" is paused"
		return stay
	}
	if first := firstBefore(s.Others, o); first != nil {
		stay.Stale, stay.StaleMessage = ReasonMaterialsChanged, fmt.Sprintf("the refresh waits for Operation %s on %s", first.Name, cluster)
		return stay
	}
	return Decision{Action: Refresh, Phase: v1.OperationSucceeded, Reason: o.Reason,
		Stale: ReasonMaterialsChanged, StaleMessage: "the refresh waits for the Lease of " + cluster}
}

// firstBefore is the oldest Operation of others older than o that wants the cluster's Lease; nil
// for none.
func firstBefore(others []Op, o Op) *Op {
	return oldest(others, func(p Op) bool { return p.before(o) && Wants(p) })
}

// decideRotation is Decide's part about the recorded rotation and the finish guards; false when it
// leaves the decision to the rest.
func decideRotation(s State) (Decision, bool) {
	o, r := s.Op, s.Recorded
	target, rot := Target(o.Spec), o.Status.Rotation
	owner := oldest(s.Others, func(p Op) bool {
		return !p.Ended() && p.Spec.Rotate != nil && Target(p.Spec) == target && p.before(o)
	})
	switch {
	case owner != nil:
		return Decision{Action: Nothing, Phase: v1.OperationPending, Reason: ReasonRotationRuns,
			Message: fmt.Sprintf("Operation %s rotates %s; this one starts once it ends", owner.Name, target)}, true
	case (r == nil || r.Target != target) && rot != nil && rot.Begun != nil:
		msg := fmt.Sprintf("the cluster's store records no rotation of %s any more: it ended", target)
		if rot.Finished != "" {
			msg += ": " + rot.Finished
		}
		return Decision{Action: End, Phase: v1.OperationSucceeded, Reason: ReasonEnded, Message: msg}, true
	case r != nil && r.Target != target:
		return Decision{Action: Nothing, Phase: v1.OperationPending, Reason: ReasonRotationRuns,
			Message: fmt.Sprintf("the cluster's store records rotation %s (%s phase); this rotation starts once it ends", r.Target, r.Phase)}, true
	}
	if rot == nil || r == nil {
		return Decision{}, false
	}
	held := heldGuards(rot.Guards, o.Spec.Rotate.FinishNow, s.OutputsCurrent)
	if len(held) == 0 {
		return Decision{}, false
	}
	wait := guardWait(held, rot.Asked, s.Now)
	if wait <= 0 {
		return Decision{}, false
	}
	reason := ReasonGuard
	if slices.ContainsFunc(held, func(g v1.RotationGuard) bool { return g.Overdue }) {
		reason = ReasonGuardOverdue
	}
	return Decision{Action: Wait, After: wait, Phase: v1.OperationPaused, Reason: reason, Message: GuardMessage(held, o.Spec.Rotate.FinishNow)}, true
}

// heldGuards are the guards that still hold the finish: those finishNow does not pass, and an
// Outputs guard only while its outputs are not all current.
func heldGuards(guards []v1.RotationGuard, finishNow, outputsCurrent bool) []v1.RotationGuard {
	return slices.DeleteFunc(slices.Clone(guards), func(g v1.RotationGuard) bool {
		return finishNow && g.Overridable || g.Kind == v1.GuardOutputs && outputsCurrent
	})
}

// guardWait is how long until the guards are worth asking again: until the earliest Until of a
// Time guard, and until GuardRequeue after asked for any other.
func guardWait(guards []v1.RotationGuard, asked *metav1.Time, now time.Time) time.Duration {
	waits := make([]time.Duration, 0, len(guards))
	for _, g := range guards {
		switch {
		case g.Until != nil:
			waits = append(waits, g.Until.Sub(now))
		case asked != nil:
			waits = append(waits, asked.Add(rotation.GuardRequeue).Sub(now))
		default:
			waits = append(waits, 0)
		}
	}
	return slices.Min(waits)
}

// GuardMessage says what the finish waits for and how to go on.
func GuardMessage(guards []v1.RotationGuard, finishNow bool) string {
	var names, overdue []string
	overridable := false
	for _, g := range guards {
		names = append(names, g.Name)
		if g.Overdue {
			overdue = append(overdue, g.Name)
		}
		overridable = overridable || g.Overridable
	}
	parts := []string{fmt.Sprintf("the finish waits for %s: %s", strs.Count(len(guards), "guard"), strings.Join(names, ", "))}
	if len(overdue) > 0 {
		verb := "have"
		if len(overdue) == 1 {
			verb = "has"
		}
		parts = append(parts, fmt.Sprintf("%s %s held longer than its flavor expects", strs.And(overdue), verb))
	}
	if overridable && !finishNow {
		parts = append(parts, "set spec.rotate.finishNow to finish now")
	}
	return strings.Join(parts, "; ")
}
