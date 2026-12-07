package controllers

import (
	"context"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=fleets,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=fleets/status,verbs=get;update;patch

// FleetReconciler sets a Fleet ready when its namespace's objects build a fleet, and not ready
// with the error when they do not, as when the namespace holds a second Fleet.
type FleetReconciler struct {
	Client client.Client
}

// SetupWithManager registers the reconciler. It runs for every Fleet of a namespace when any
// fleet object of the namespace changes.
func (r *FleetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).Named("fleet")
	return namespaceWatches(b, inNamespace(r.Client, func() client.ObjectList { return &v1.FleetList{} })).Complete(r)
}

// Reconcile builds the Fleet's namespace and sets its Ready condition.
func (r *FleetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var f v1.Fleet
	if err := r.Client.Get(ctx, req.NamespacedName, &f); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	ready := metav1.Condition{Type: v1.ConditionReady, Status: metav1.ConditionTrue, Reason: ReasonBuilt,
		Message: "the namespace's objects build the fleet", ObservedGeneration: f.Generation}
	objs, err := kube.List(ctx, r.Client, req.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	if _, err := objs.Build(ctx, fleet.Options{}); err != nil {
		ready.Status, ready.Reason, ready.Message = metav1.ConditionFalse, ReasonBuildFailed, err.Error()
	}
	before := f.DeepCopy()
	meta.SetStatusCondition(&f.Status.Conditions, ready)
	return ctrl.Result{}, patchStatus(ctx, r.Client, &f, client.MergeFrom(before), before.Status, f.Status)
}
