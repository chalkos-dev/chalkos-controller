package ops

import (
	"context"
	"errors"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/revocation"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// Lists changes the cluster's revocation lists, like chalkctl node revoke, unrevoke, prune-revoked
// and remove. It takes the cluster's token and runs the pending revocations. Then it writes the
// lists, lets the cluster's flavor handle the revocation and pushes the new trust to every node.
//
// Before the write, it records the cutoff and the trust generation in the Operation's status. A
// resumed job uses the recorded cutoff, so a second write never moves it.
//
// A removal runs the remove phase first. The phase has a run ID derived from the Operation, so
// chalkd does not repeat an action that already answered.
func Lists(ctx context.Context, env *Env, job Job) (Outcome, error) {
	kind, name := KindOf(job.Spec), nameOf(job.Spec)
	out := Outcome{Revocation: job.Status.Revocation.DeepCopy()}
	resumed := out.Revocation != nil
	ch, ctx, fence, err := env.fence(ctx)
	if err != nil {
		return out, err
	}
	out.Fence = fence
	if !resumed {
		if err := refuseBefore(kind, name, *env.Secrets, ch); err != nil {
			return out, err
		}
		if kind == KindRemove {
			if err := ch.RemovePhase(ctx, name, "remove-"+name+"-"+job.UID); err != nil {
				return out, fmt.Errorf("the remove phase of %s stopped: %w; the name is not retired yet", name, err)
			}
		}
		out.Revocation = &v1.OperationRevocation{TrustFrom: int64(env.Secrets.TrustGeneration)}
		if kind == KindRevoke {
			// Use the same cutoff as Revoke: one second after the current second.
			cutoff := metav1.NewTime(time.Now().UTC().Truncate(time.Second).Add(time.Second))
			out.Revocation.IssuedBefore = &cutoff
		}
		if err := env.progress(out); err != nil {
			return out, err
		}
	}
	r := out.Revocation
	if _, err := ch.Lists(ctx, func(s *clustersecrets.Secrets) error { return changeLists(kind, name, job.Spec, s, r) }); err != nil && !errors.Is(err, revocation.ErrUnchanged) {
		return out, err
	}
	r.TrustTo = int64(env.Secrets.TrustGeneration)
	if kind == KindRevoke || kind == KindRetire || kind == KindRemove {
		if r.Pending, err = ch.Entry(ctx, name, kind != KindRevoke); err != nil {
			return out, err
		}
	}
	rep, err := ch.Push(ctx, uint64(r.TrustFrom))
	r.Pushed, r.Unreachable = int32(len(rep.Pushed)), rep.Unreachable
	if rep.Asked > 0 {
		for _, line := range rep.Lines() {
			env.say("%s", line)
			out.Last = line
		}
	}
	if err != nil {
		return out, err
	}
	out.Phase, out.Reason, out.Message = v1.OperationSucceeded, ReasonSucceeded, done(kind, name, r)
	return out, nil
}

// nameOf returns the name the spec changes, or "" for a prune.
func nameOf(spec v1.OperationSpec) string {
	switch {
	case spec.Revoke != nil:
		return spec.Revoke.Name
	case spec.Unrevoke != nil:
		return spec.Unrevoke.Name
	case spec.Remove != nil:
		return spec.Remove.Name
	}
	return ""
}

// refuseBefore checks the request before anything is recorded or written. Like chalkctl, it refuses
// to unrevoke a name that is retired or has no cutoff, and to remove a name that is not in the
// cluster's documents. A prune while revocations are pending returns a normal error, so it is tried
// again later.
func refuseBefore(kind Kind, name string, s clustersecrets.Secrets, ch *revocation.Change) error {
	switch kind {
	case KindUnrevoke:
		if s.IsRetired(name) {
			return &Refused{Err: s.Unrevoke(name)}
		}
		if _, ok := s.CutoffOf(name); !ok {
			return &Refused{Err: fmt.Errorf("%s is not revoked", name)}
		}
	case KindRemove:
		if !ch.Listed(name) {
			return &Refused{Err: fmt.Errorf("no MachinePool or Machine of the cluster declares %s", name)}
		}
	case KindPrune:
		if p := s.PendingRevocations; len(p) > 0 {
			var names []string
			for _, e := range p {
				names = append(names, e.Name)
			}
			return fmt.Errorf("revocations of %s are pending; prune-revoked drops nothing until the flavor takes them, which the cluster's next run tries again", strs.And(names))
		}
	}
	return nil
}

// changeLists applies the change of the given kind for name to the lists in s. A revoke writes the
// cutoff recorded in r, unless the store already has that cutoff or a later one. A prune records in
// r what it pruned. If nothing changes, changeLists returns revocation.ErrUnchanged. Errors from
// the lists, for example for a revoke of a retired name, are returned as *Refused.
func changeLists(kind Kind, name string, spec v1.OperationSpec, s *clustersecrets.Secrets, r *v1.OperationRevocation) error {
	var err error
	switch kind {
	case KindRevoke:
		cutoff := r.IssuedBefore.Time
		if held, ok := s.CutoffOf(name); ok && !held.Before(cutoff) {
			return revocation.ErrUnchanged
		}
		// Revoke sets the cutoff one second after the time it gets.
		_, err = s.Revoke(name, spec.Revoke.Reason, cutoff.Add(-time.Second))
	case KindRetire, KindRemove:
		var changed bool
		if changed, err = s.Retire(name); err == nil && !changed {
			return revocation.ErrUnchanged
		}
	case KindUnrevoke:
		// refuseBefore has checked that there was a cutoff. If it is gone now, a resumed job has
		// already written the change.
		if _, ok := s.CutoffOf(name); !ok {
			return revocation.ErrUnchanged
		}
		err = s.Unrevoke(name)
	case KindPrune:
		if r.Pruned, err = s.PruneRevocations(time.Now()); err == nil && len(r.Pruned) == 0 {
			return revocation.ErrUnchanged
		}
	}
	if err != nil {
		return &Refused{Err: err}
	}
	return nil
}

// done returns the Operation's last message, which says what changed.
func done(kind Kind, name string, r *v1.OperationRevocation) string {
	var what string
	switch kind {
	case KindRevoke:
		what = fmt.Sprintf("certificates of %s issued before %s are revoked", name, r.IssuedBefore.UTC().Format(time.RFC3339))
	case KindRetire:
		what = fmt.Sprintf("%s is retired; the name can never be issued again", name)
	case KindRemove:
		what = fmt.Sprintf("%s is removed and its name retired", name)
	case KindUnrevoke:
		what = fmt.Sprintf("%s has no cutoff any more", name)
	case KindPrune:
		what = "pruned nothing: every cutoff may still refuse a valid certificate"
		if len(r.Pruned) > 0 {
			what = fmt.Sprintf("pruned %s, whose certificates have all expired", strs.And(r.Pruned))
		}
	}
	if r.TrustTo != r.TrustFrom {
		what += fmt.Sprintf("; trust generation %d → %d, pushed to %d nodes", r.TrustFrom, r.TrustTo, r.Pushed)
	}
	if r.Pending {
		what += "; the cluster's flavor has not taken it yet, and the cluster's next run tries again"
	}
	return what
}
