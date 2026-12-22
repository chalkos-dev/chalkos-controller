package controllers

import (
	"context"
	"slices"
	"strings"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// refGVK returns the kind of an externalRef.
func refGVK(r *api.ExternalRef) schema.GroupVersionKind {
	return schema.FromAPIVersionAndKind(r.APIVersion, r.Kind)
}

// refKinds returns the distinct kinds of the class's externalRefs.
func refKinds(class *api.ProvisionClass) []schema.GroupVersionKind {
	var out []schema.GroupVersionKind
	for _, res := range class.Spec.Resources {
		if res.ExternalRef != nil && !slices.Contains(out, refGVK(res.ExternalRef)) {
			out = append(out, refGVK(res.ExternalRef))
		}
	}
	return out
}

// refMatches reports whether the externalRef may read obj, by its name or its labels. If the name
// or selector contains a ${} expression or cannot be parsed, every object matches.
func refMatches(r *api.ExternalRef, obj client.Object) bool {
	m := r.Metadata
	switch {
	case strings.Contains(m.Name, "${"):
		return true
	case m.Name != "":
		return m.Name == obj.GetName()
	case m.Selector == nil:
		return true
	}
	for k, v := range m.Selector.MatchLabels {
		if strings.Contains(k, "${") || strings.Contains(v, "${") {
			return true
		}
	}
	for _, e := range m.Selector.MatchExpressions {
		if strings.Contains(e.Key, "${") || slices.ContainsFunc(e.Values, func(v string) bool { return strings.Contains(v, "${") }) {
			return true
		}
	}
	sel, err := metav1.LabelSelectorAsSelector(m.Selector)
	return err != nil || sel.Matches(labels.Set(obj.GetLabels()))
}

// refTargets returns requests for the Provisions in obj's namespace whose class may read obj, which
// is of the kind gvk, through an externalRef.
func refTargets(gvk schema.GroupVersionKind, obj client.Object, classes []api.ProvisionClass, provisions []api.Provision) []reconcile.Request {
	reads := map[string]bool{}
	for _, c := range classes {
		reads[c.Name] = slices.ContainsFunc(c.Spec.Resources, func(res api.ProvisionResource) bool {
			return res.ExternalRef != nil && refGVK(res.ExternalRef) == gvk && refMatches(res.ExternalRef, obj)
		})
	}
	var out []reconcile.Request
	for _, p := range provisions {
		if p.Namespace == obj.GetNamespace() && reads[p.Spec.ClassRef.Name] {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&p)})
		}
	}
	return out
}

// refWatches watches the kinds that Ready classes read through externalRefs. When such an object
// changes, the Provisions that read it are evaluated again. The informers only cache metadata, and
// the Provision reconciler reads the objects past the cache.
//
// controller-runtime cannot stop a single watch. If no class reads a kind any more, its idle
// informer stays until the controller restarts.
type refWatches struct {
	ctrl   controller.Controller
	cache  cache.Cache
	client client.Client

	mu      sync.Mutex
	watched map[schema.GroupVersionKind]bool
}

// ensure starts watches for those kinds of the class's externalRefs that are not watched yet.
func (w *refWatches) ensure(class *api.ProvisionClass) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, gvk := range refKinds(class) {
		if w.watched[gvk] {
			continue
		}
		obj := &metav1.PartialObjectMetadata{}
		obj.SetGroupVersionKind(gvk)
		if err := w.ctrl.Watch(source.Kind(w.cache, obj, handler.TypedEnqueueRequestsFromMapFunc(w.targets(gvk)),
			predicate.TypedResourceVersionChangedPredicate[*metav1.PartialObjectMetadata]{})); err != nil {
			return err
		}
		if w.watched == nil {
			w.watched = map[schema.GroupVersionKind]bool{}
		}
		w.watched[gvk] = true
	}
	return nil
}

// targets maps a changed object of the kind gvk to the Provisions that read it.
func (w *refWatches) targets(gvk schema.GroupVersionKind) handler.TypedMapFunc[*metav1.PartialObjectMetadata, reconcile.Request] {
	return func(ctx context.Context, obj *metav1.PartialObjectMetadata) []reconcile.Request {
		var classes api.ProvisionClassList
		var provisions api.ProvisionList
		if err := w.client.List(ctx, &classes); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "list the ProvisionClasses")
			return nil
		}
		if err := w.client.List(ctx, &provisions, client.InNamespace(obj.Namespace)); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "list the Provisions")
			return nil
		}
		return refTargets(gvk, obj, classes.Items, provisions.Items)
	}
}
