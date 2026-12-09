package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotate"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
	"github.com/chalkos-dev/chalkos/pkg/sdk/runsetup"
)

// Rotate steps the rotation of the job's target until its finish guards hold it, a node stops it
// or it ends, as chalkctl rotate does: under the cluster's token, after its pending
// revocations, over its nodes, coordinators first. A rotation of materials generates them from
// the declarations of the cluster's images. It refuses what cannot start, as a target the images
// do not declare, before the store records anything; once the rotation began, every failure is
// tried again.
func Rotate(ctx context.Context, env *Env, job Job) (Outcome, error) {
	out := Outcome{Rotation: job.Status.Rotation.DeepCopy()}
	spec, c := job.Spec.Rotate, env.Cluster
	t, err := clustersecrets.ParseTarget(Target(job.Spec), []string{c.Name()})
	if err != nil {
		return out, &Refused{Err: err}
	}
	// The finish waits for the outputs the cluster's run Operations derive from the rotated
	// materials while they are stale.
	req := rotation.Request{Target: t, Begin: job.Begin, FinishNow: spec.FinishNow, Outputs: env.Outputs}
	if !t.IsCA() && !t.IsNodeIssuer() {
		d, _, err := deliver.ClusterDeclarations(c.Fleet(), false)
		if err != nil {
			return out, err
		}
		req.Declarations = d
		if req.Bundle, err = c.Bundle(); err != nil {
			return out, err
		}
		if job.Begin {
			if _, err := t.Materials(d); err != nil {
				return out, &Refused{Err: err}
			}
		}
	}
	nodes, err := rotate.Nodes(c)
	if err != nil {
		return out, err
	}
	_, ctx, out.Fence, err = env.fence(ctx)
	if err != nil {
		return out, err
	}
	// The driver's calls carry the token ctx carries.
	d := &rotation.Driver{Flavors: c.Flavors(), Timeout: env.Timeout, Say: env.say, Call: env.Call}
	waits := rotate.NewWaits(env.Timeout, min(10*env.Poll, env.Timeout))
	begun := !job.Begin
	for {
		p, err := d.Step(ctx, env.Rotations, nodes, req)
		for _, w := range p.Warnings {
			env.warn("%s", w)
		}
		out.Rotation = rotationStatus(t, p, out.Rotation)
		if p.Saved == rotation.TransitionBegin {
			// Once begun, no later Step begins another: a rotation that ended outside meanwhile
			// is not started again.
			begun, req.Begin = true, false
		}
		var stop error
		if err == nil {
			stop = waits.Stop(p.WaitingFor.Nodes)
		}
		switch {
		case err != nil && !begun && refusal(ctx, err):
			return out, &Refused{Err: err}
		case err != nil:
			return out, err
		case stop != nil:
			return out, fmt.Errorf("the %s phase of rotation %s stopped: %w", out.Rotation.Phase, t, stop)
		case p.Finished != nil:
			out.Phase, out.Reason, out.Message = v1.OperationSucceeded, ReasonSucceeded, "rotation "+t.String()+" is finished: "+out.Rotation.Finished
			return out, nil
		case len(p.WaitingFor.Guards) > 0:
			// The job releases the Lease at its guards; Decide asks them again.
			out.Phase, out.Reason = v1.OperationPaused, ReasonGuard
			if slices.ContainsFunc(out.Rotation.Guards, func(g v1.RotationGuard) bool { return g.Overdue }) {
				out.Reason = ReasonGuardOverdue
			}
			out.Message = GuardMessage(out.Rotation.Guards, spec.FinishNow)
			return out, nil
		}
		if err := env.progress(out); err != nil {
			return out, err
		}
		if len(p.WaitingFor.Nodes) == 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return out, context.Cause(ctx)
		case <-time.After(env.Poll):
		}
	}
}

// refusal reports whether a Step's error before the rotation began says the rotation cannot
// start, rather than that the store, the Lease, a node or the context failed, or that another
// rotation of the cluster began meanwhile, which Decide waits for.
func refusal(ctx context.Context, err error) bool {
	_, other := errors.AsType[*clustersecrets.ErrRotationRuns](err)
	return ctx.Err() == nil && !other && !errors.Is(err, rotation.ErrConflict) && !errors.Is(err, ErrUnavailable) && !runsetup.Unreachable(err)
}

// rotationStatus is the rotation's status after a Step's progress p, over prev.
func rotationStatus(t clustersecrets.Target, p rotation.Progress, prev *v1.OperationRotation) *v1.OperationRotation {
	r := &v1.OperationRotation{Target: t.String()}
	if prev != nil {
		r.Begun, r.Phase, r.Applied = prev.Begun, prev.Phase, prev.Applied
	}
	if rot := p.Rotation; rot != nil {
		begun := metav1.NewTime(rot.Begun)
		r.Begun, r.Phase, r.Applied = &begun, string(rot.Phase), rot.Applied
	}
	if len(p.WaitingFor.Guards) > 0 {
		asked := metav1.Now()
		r.Asked = &asked
	}
	for _, g := range p.WaitingFor.Guards {
		rg := v1.RotationGuard{Kind: v1.RotationGuardKind(g.Kind), Name: g.Name, Reason: g.Reason, Overridable: g.Overridable, Overdue: g.Overdue}
		if !g.Until.IsZero() {
			until := metav1.NewTime(g.Until)
			rg.Until = &until
		}
		if g.Hook != nil {
			rg.Answer = g.Hook.Answer
		}
		for _, o := range g.Outputs {
			rg.Outputs = append(rg.Outputs, o.ID)
		}
		r.Guards = append(r.Guards, rg)
	}
	for _, w := range p.WaitingFor.Nodes {
		r.Waiting = append(r.Waiting, fmt.Sprintf("%s: waiting for %s", w.Node, w.What))
	}
	if f := p.Finished; f != nil {
		r.Finished = strings.TrimSpace(strings.TrimSuffix(f.State, ".") + ". " + f.Advice)
	}
	return r
}
