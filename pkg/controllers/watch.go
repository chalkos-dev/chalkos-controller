package controllers

import (
	"context"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// specChanged passes a change of an object's spec, and not one of its status alone.
var specChanged = builder.WithPredicates(predicate.GenerationChangedPredicate{})

// machineChanged passes a change of a Machine's spec or of its owner references: whether a pool
// owns a Machine decides whether its cluster reads it as a document of its own.
var machineChanged = builder.WithPredicates(machinePredicate)

// machinePredicate is the predicate of machineChanged.
var machinePredicate = predicate.Or[client.Object](
	predicate.GenerationChangedPredicate{},
	predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		return !equality.Semantic.DeepEqual(e.ObjectOld.GetOwnerReferences(), e.ObjectNew.GetOwnerReferences())
	}},
)

// inNamespace maps an object to a request for each object of list's kind in its namespace.
func inNamespace(c client.Client, newList func() client.ObjectList) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		l := newList()
		if err := c.List(ctx, l, client.InNamespace(o.GetNamespace())); err != nil {
			ctrl.LoggerFrom(ctx).Error(err, "list the objects of a namespace")
			return nil
		}
		var out []reconcile.Request
		_ = meta.EachListItem(l, func(item runtime.Object) error {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(item.(client.Object))})
			return nil
		})
		return out
	})
}

// clusterOf maps a MachinePool, a Machine, an Endpoint or an Operation to a request for the Cluster its
// spec.clusterRef names. An update maps the object before and after it, so a pool moved to another cluster
// reconciles both.
func clusterOf(_ context.Context, o client.Object) []reconcile.Request {
	var name string
	switch o := o.(type) {
	case *v1.MachinePool:
		name = o.Spec.ClusterRef.Name
	case *v1.Machine:
		name = o.Spec.ClusterRef.Name
	case *v1.Endpoint:
		name = o.Spec.ClusterRef.Name
	case *v1.Operation:
		name = o.Spec.ClusterRef.Name
	}
	if name == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
}

// specOrAnnotations passes a change of an object's spec or its annotations, which ask the
// controller for something, as to abandon a run.
var specOrAnnotations = predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{})
