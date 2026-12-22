package ops

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// Renew issues new node certificates from the cluster's node issuer and delivers them, like
// chalkctl node renew. It covers the nodes in the spec, or every node, and takes the cluster's
// token. A resumed job skips the nodes that the Operation's status lists as renewed.
//
// It refuses a cluster whose images let the nodes renew their certificates themselves, and a
// cluster whose documents still list a retired name.
func Renew(ctx context.Context, env *Env, job Job) (Outcome, error) {
	out := Outcome{Renewed: slices.Clone(job.Status.Renewed)}
	c, st := env.Cluster, env.setup()
	if !st.Renews() {
		return out, &Refused{Err: fmt.Errorf("the images of cluster %s share the node issuer with nodes that renew the cluster's certificates themselves", c.Name())}
	}
	if err := deliver.RetiredListed(c, *env.Secrets); err != nil {
		return out, &Refused{Err: err}
	}
	names := job.Spec.Renew.Nodes
	if job.Spec.Renew.All {
		names = c.NodeNames()
	}
	if unknown := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return slices.Contains(c.NodeNames(), n) }); len(unknown) > 0 {
		return out, &Refused{Err: fmt.Errorf("%s: no node of cluster %s", strs.And(unknown), c.Name())}
	}
	_, ctx, fence, err := env.fence(ctx)
	if err != nil {
		return out, err
	}
	out.Fence = fence
	var errs []error
	for _, n := range names {
		if slices.Contains(out.Renewed, n) {
			continue
		}
		leaf, err := st.RenewNode(ctx, n)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out.Renewed = append(out.Renewed, n)
		out.Last = fmt.Sprintf("%s serves a new node certificate; it expires %s", n, leaf.NotAfter.UTC().Format(time.RFC3339))
		env.say("%s", out.Last)
		if err := env.progress(out); err != nil {
			return out, err
		}
	}
	slices.Sort(out.Renewed)
	if err := errors.Join(errs...); err != nil {
		return out, err
	}
	out.Phase, out.Reason, out.Message = v1.OperationSucceeded, ReasonSucceeded, "renewed the node certificates of "+strs.And(out.Renewed)
	return out, nil
}
