package provision

import (
	"cmp"
	"context"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// tiers orders objects for removal: Machines first, then the rest by wave, highest first.
func tiers(objs []api.ProvisionObject) [][]api.ProvisionObject {
	rank := func(o api.ProvisionObject) int32 {
		gv, _ := schema.ParseGroupVersion(o.APIVersion)
		if removedFirst(schema.GroupKind{Group: gv.Group, Kind: o.Kind}) {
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
// everything after it.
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
			d := decideRemove(owner{provision: p.Name}, o, live)
			if d.action == gone {
				continue
			}
			left = true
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
