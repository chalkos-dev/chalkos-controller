// The comments // --8<-- mark the section the docs include.

package ops

import (
	"context"
	"fmt"
)

// Execute runs the job's Operation and returns its outcome so far, even on an error. A *Refused
// error fails the Operation. Any other error means the job is tried again.
func Execute(ctx context.Context, env *Env, job Job) (Outcome, error) {
	// --8<-- [start:kinds]
	switch KindOf(job.Spec) {
	case KindRotate:
		return Rotate(ctx, env, job)
	case KindRevoke, KindRetire, KindUnrevoke, KindPrune, KindRemove:
		return Lists(ctx, env, job)
	case KindRenew:
		return Renew(ctx, env, job)
	case KindRun:
		return Run(ctx, env, job)
	case KindDisrupt:
		return Disrupt(ctx, env, job)
	}
	// --8<-- [end:kinds]
	return Outcome{}, &Refused{Err: fmt.Errorf("the controller runs no %q Operation", KindOf(job.Spec))}
}
