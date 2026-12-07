package controllers

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/chalkos-dev/chalkos-controller/api/v1alpha1"
)

// MachineReconciler labels each Machine with its cluster, fleet.chalkos.dev/cluster, from its
// pool's clusterRef: a Machine written by hand as well as one its pool created. A Machine whose pool
// does not exist loses the label.
type MachineReconciler struct {
	Client client.Client
}

// SetupWithManager registers the reconciler. It runs for a change of a Machine's spec or labels,
// and for each Machine of a pool when the pool changes.
func (r *MachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("machine").
		For(&v1.Machine{}, builder.WithPredicates(predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{}))).
		Watches(&v1.MachinePool{}, handler.EnqueueRequestsFromMapFunc(r.members), specChanged).
		Complete(r)
}

// members are the Machines whose poolRef names the pool.
func (r *MachineReconciler) members(ctx context.Context, o client.Object) []reconcile.Request {
	var l v1.MachineList
	if err := r.Client.List(ctx, &l, client.InNamespace(o.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list the Machines of a pool's namespace")
		return nil
	}
	var out []reconcile.Request
	for _, m := range l.Items {
		if m.Spec.PoolRef.Name == o.GetName() {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&m)})
		}
	}
	return out
}

// Reconcile sets the Machine's cluster label to its pool's cluster.
func (r *MachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var m v1.Machine
	if err := r.Client.Get(ctx, req.NamespacedName, &m); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	var pool v1.MachinePool
	cluster := ""
	switch err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.PoolRef.Name}, &pool); {
	case err == nil:
		cluster = pool.Spec.ClusterRef.Name
	case !apierrors.IsNotFound(err):
		return ctrl.Result{}, err
	}
	have, ok := m.Labels[v1.LabelCluster]
	if have == cluster && ok == (cluster != "") {
		return ctrl.Result{}, nil
	}
	before := m.DeepCopy()
	if cluster == "" {
		delete(m.Labels, v1.LabelCluster)
	} else {
		if m.Labels == nil {
			m.Labels = map[string]string{}
		}
		m.Labels[v1.LabelCluster] = cluster
	}
	return ctrl.Result{}, r.Client.Patch(ctx, &m, client.MergeFrom(before))
}
