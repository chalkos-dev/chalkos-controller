// The comments // --8<-- mark the section the docs include.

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

// Recorded is the rotation recorded in the cluster's secrets store.
type Recorded struct {
	// Target is <cluster>/<name>.
	Target, Phase string
	Begun         time.Time
}

// State is the input of Decide.
type State struct {
	Op Op
	// Others are the other Operations of the same cluster.
	Others []Op
	// Recorded is the rotation recorded in the cluster's secrets store, or nil if there is none. It
	// is only set for a rotation.
	Recorded *Recorded
	// OutputsCurrent is set for a rotation that waits at an Outputs guard once none of the listed
	// outputs is stale. The rotation then continues immediately.
	OutputsCurrent bool
	// Active is true while a job of the Operation runs.
	Active bool
	// Paused is true while the Operation's cluster is paused. No new job starts then, but a running
	// job continues.
	Paused bool
	// Now is the time of the decision. RetryAfter is how long to wait after a failed attempt.
	Now        time.Time
	RetryAfter time.Duration
}

// Action is what the controller should do.
type Action string

const (
	// Nothing means there is nothing to do now. A change to this Operation or another one triggers
	// the next decision.
	Nothing Action = "Nothing"
	// Start starts the Operation's job.
	Start Action = "Start"
	// Refresh starts a job that runs a succeeded run Operation again, because its outputs are
	// stale.
	Refresh Action = "Refresh"
	// Wait decides again after the decision's After.
	Wait Action = "Wait"
	// End ends the Operation without a job, in the decision's phase.
	End Action = "End"
)

// Decision is what the controller does about an Operation, and the phase and conditions to show.
type Decision struct {
	Action          Action
	Phase           v1.OperationPhase
	Reason, Message string
	After           time.Duration
	// Begin applies to Start of a rotation. If true, the job begins a new rotation. If false, it
	// continues the one recorded in the store.
	Begin bool
	// Stale and StaleMessage are the reason and message to write to the Stale condition. If Stale
	// is empty, the condition does not change.
	Stale, StaleMessage string
}

// Decide decides what the controller does about an Operation:
//
//   - An Operation that has ended does not change. The exception is a run Operation with stale
//     outputs: it is refreshed once no older Operation wants the Lease. After a failed refresh, the
//     next one waits for RetryAfter.
//   - An Operation with a running job continues.
//   - While the cluster is paused, no job starts, not even a refresh.
//   - If several unfinished Operations rotate the same target, the oldest goes first and the others
//     wait. A rotation also waits while the store records a rotation of another target. If the store
//     already records a rotation of its own target, it continues that one, even if chalkctl began it.
//     If its rotation began but is no longer in the store, the rotation has ended.
//   - A rotation at its finish guards waits. For Time guards it waits until the earliest Until. For
//     other guards it waits for rotation.GuardRequeue after they were last asked.
//     spec.rotate.finishNow skips the overridable guards. An Outputs guard passes once OutputsCurrent
//     is true.
//   - An Operation whose last attempt failed waits for RetryAfter after that attempt.
//   - The oldest Operation of the cluster that wants the Lease goes first.
//   - Otherwise the Operation starts. It is Pending until its job has the cluster's Lease.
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

// decideEnded decides about an Operation that has ended. It only acts on a run Operation that
// succeeded and whose outputs went stale in a rotation. If the Operation is Refreshing but has no
// job, a restart interrupted the refresh, and it starts again.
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

// firstBefore returns the oldest Operation in others that is older than o and wants the cluster's
// Lease, or nil if there is none.
func firstBefore(others []Op, o Op) *Op {
	return oldest(others, func(p Op) bool { return p.before(o) && Wants(p) })
}

// decideRotation handles the recorded rotation and the finish guards for Decide. It returns false
// if neither affects the decision.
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

// --8<-- [start:held]

// heldGuards returns the guards that still block the finish. It leaves out the guards that
// finishNow overrides, and an Outputs guard once its outputs are current.
func heldGuards(guards []v1.RotationGuard, finishNow, outputsCurrent bool) []v1.RotationGuard {
	return slices.DeleteFunc(slices.Clone(guards), func(g v1.RotationGuard) bool {
		return finishNow && g.Overridable || g.Kind == v1.GuardOutputs && outputsCurrent
	})
}

// --8<-- [end:held]

// guardWait returns how long to wait before asking the guards again. A Time guard is worth asking
// at its Until, any other guard GuardRequeue after asked. The earliest of these counts.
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

// GuardMessage says what the finish waits for and what the user can do about it.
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
