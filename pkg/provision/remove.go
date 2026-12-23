// The comments // --8<-- mark the section the docs include.

package provision

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// --8<-- [start:tiers]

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

// --8<-- [end:tiers]

// remove deletes the objects tier by tier. It only starts a tier once every object of the earlier
// tiers is gone. It returns the objects that are not gone yet.
//
// A held object stays, and so does everything after it. The same applies to an object that belongs
// to someone else, which is also reported as a conflict.
func (l *Loop) remove(ctx context.Context, p *api.Provision, objs []api.ProvisionObject, res *Result) ([]api.ProvisionObject, error) {
	ts := tiers(objs)
	for i, tier := range ts {
		left := false
		for _, o := range tier {
			live, err := l.get(ctx, p, o)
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
				// Someone else's object may depend on what the next tier removes. For example,
				// their Machine of the same name may use the VM. Stop here and remove nothing
				// further.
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

// get reads the entry's object through its recorded API version, or through a served one if that
// version has been retired. A client that cached the retired version gets NotFound for an object
// that still exists, so NotFound only counts if fresh discovery still lists the kind under that
// version.
func (l *Loop) get(ctx context.Context, p *api.Provision, o api.ProvisionObject) (*unstructured.Unstructured, error) {
	live := &unstructured.Unstructured{}
	live.SetAPIVersion(o.APIVersion)
	live.SetKind(o.Kind)
	key := client.ObjectKey{Namespace: p.Namespace, Name: o.Name}
	err := l.Reader.Get(ctx, key, live)
	if !meta.IsNoMatchError(err) && !apierrors.IsNotFound(err) {
		return live, err
	}
	gk, recorded := gkOf(o), live.GroupVersionKind().Version
	version, derr := l.servedVersion(gk, recorded)
	if meta.IsNoMatchError(derr) {
		// No served version has this kind, so the NotFound is correct.
		return nil, errors.Join(err, derr)
	} else if derr != nil {
		// Discovery failed, so the object may exist in another version. The error must not look
		// like a NotFound.
		return nil, fmt.Errorf("%v; discovery: %w", err, derr)
	}
	if version == recorded {
		return live, err
	}
	if r, ok := l.Client.RESTMapper().(meta.ResettableRESTMapper); ok {
		r.Reset()
	}
	live.SetGroupVersionKind(gk.WithVersion(version))
	return live, l.Reader.Get(ctx, key, live)
}

// servedVersion returns a version of the group in which the API server serves the kind now, from
// fresh discovery. It prefers recorded, then the group's preferred version, then any other.
func (l *Loop) servedVersion(gk schema.GroupKind, recorded string) (string, error) {
	groups, err := l.Discovery.ServerGroups()
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(groups.Groups, func(g metav1.APIGroup) bool { return g.Name == gk.Group })
	if i < 0 {
		return "", &meta.NoKindMatchError{GroupKind: gk}
	}
	g := groups.Groups[i]
	versions := []string{recorded, g.PreferredVersion.Version}
	for _, v := range g.Versions {
		versions = append(versions, v.Version)
	}
	for _, v := range versions {
		if !slices.ContainsFunc(g.Versions, func(gv metav1.GroupVersionForDiscovery) bool { return gv.Version == v }) {
			continue
		}
		rs, err := l.Discovery.ServerResourcesForGroupVersion(schema.GroupVersion{Group: gk.Group, Version: v}.String())
		if apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return "", err
		}
		if slices.ContainsFunc(rs.APIResources, func(r metav1.APIResource) bool { return r.Kind == gk.Kind }) {
			return v, nil
		}
	}
	return "", &meta.NoKindMatchError{GroupKind: gk}
}
