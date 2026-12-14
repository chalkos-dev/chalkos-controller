package provision

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// tiers orders objects for removal: Machines first, then the rest by wave, highest first.
func tiers(objs []api.ProvisionObject) [][]api.ProvisionObject {
	rank := func(o api.ProvisionObject) int32 {
		if removedFirst(gkOf(o)) {
			return 1 << 30
		}
		return o.Wave
	}
	sorted := slices.Clone(objs)
	slices.SortStableFunc(sorted, func(a, b api.ProvisionObject) int { return cmp.Compare(rank(b), rank(a)) })
	var out [][]api.ProvisionObject
	for i, o := range sorted {
		if i == 0 || rank(o) != rank(sorted[i-1]) {
			out = append(out, nil)
		}
		out[len(out)-1] = append(out[len(out)-1], o)
	}
	return out
}

// remove deletes the objects tier by tier: a tier's objects are deleted once every object of the
// tiers before it is gone. It returns the objects not gone yet. A held object stays, and so does
// everything after it; so does an object that is not the Provision's, which the loop reports as a
// conflict.
func (l *Loop) remove(ctx context.Context, p *api.Provision, objs []api.ProvisionObject, res *Result) ([]api.ProvisionObject, error) {
	ts := tiers(objs)
	for i, tier := range ts {
		left := false
		for _, o := range tier {
			live := &unstructured.Unstructured{}
			live.SetAPIVersion(o.APIVersion)
			live.SetKind(o.Kind)
			err := l.Reader.Get(ctx, client.ObjectKey{Namespace: p.Namespace, Name: o.Name}, live)
			if apierrors.IsNotFound(err) {
				live = nil
			} else if err != nil {
				return slices.Concat(ts[i:]...), err
			}
			d := decideRemove(ownerOf(p), o, live)
			if d.action == gone {
				continue
			}
			left = true
			if d.action == conflict {
				// The object is not the Provision's, yet it may stand where the entry's stood, such
				// as someone's own Machine of the name that uses the VM the next tier holds. The loop
				// leaves it alone and removes nothing after it.
				res.Conflicts = append(res.Conflicts, fmt.Sprintf("%s %s (%s; removal waits until someone deletes it)", o.Kind, o.Name, d.reason))
				continue
			}
			if why, err := held(ctx, l.Reader, live); err != nil {
				return slices.Concat(ts[i:]...), err
			} else if why != "" {
				res.Held = append(res.Held, why)
				continue
			}
			if d.action == wait {
				continue
			}
			if err := l.Client.Delete(ctx, live, client.Preconditions{UID: &d.uid}); client.IgnoreNotFound(err) != nil {
				return slices.Concat(ts[i:]...), err
			}
		}
		if left {
			return slices.Concat(ts[i:]...), nil
		}
	}
	return nil, nil
}
