package controllers

import (
	"context"
	"fmt"
	"strings"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/chalkos-dev/chalkos-controller/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/fleetset"
)

// Reasons of the conditions the Cluster reconciler sets.
const (
	// ReasonBuilt: the namespace's objects build a fleet, and each node of the cluster a config.
	ReasonBuilt = "Built"
	// ReasonBuildFailed: the namespace's objects build no fleet.
	ReasonBuildFailed = "BuildFailed"
	// ReasonNodeConfigFailed: of some nodes of the cluster no config builds.
	ReasonNodeConfigFailed = "NodeConfigFailed"
	// ReasonNotObserved: a Machine's desired config is known; the controller does not read the
	// config its node runs yet.
	ReasonNotObserved = "NotObserved"
	// ReasonSecretSources: a Machine's config takes Secret values from sources, which the
	// controller does not resolve yet, so its desired version is unknown.
	ReasonSecretSources = "SecretSources"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=fleets;clusters,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=fleets/status;clusters/status;machines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machineconfigs,verbs=get;list;watch

// ClusterReconciler builds the fleet of a Cluster's namespace and writes what it gives the
// cluster: its members in the Cluster's status and each member's desired config version in its
// Machine's status. A fleet that does not build makes the Cluster and the Fleet not ready.
type ClusterReconciler struct {
	Client client.Client
}

// SetupWithManager registers the reconciler. It runs for every Cluster of a namespace when a
// Fleet, MachinePool, Machine or MachineConfig of the namespace changes, since each can change
// every cluster's nodes and their documents.
func (r *ClusterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	clusters := handler.EnqueueRequestsFromMapFunc(r.clusters)
	spec := builder.WithPredicates(predicate.GenerationChangedPredicate{})
	return ctrl.NewControllerManagedBy(mgr).
		Named("cluster").
		For(&v1.Cluster{}, spec).
		Watches(&v1.Fleet{}, clusters, spec).
		Watches(&v1.MachinePool{}, clusters, spec).
		Watches(&v1.Machine{}, clusters, spec).
		Watches(&v1.MachineConfig{}, clusters).
		Complete(r)
}

// clusters are the Clusters of the object's namespace.
func (r *ClusterReconciler) clusters(ctx context.Context, o client.Object) []reconcile.Request {
	var l v1.ClusterList
	if err := r.Client.List(ctx, &l, client.InNamespace(o.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list the Clusters of a namespace")
		return nil
	}
	out := make([]reconcile.Request, 0, len(l.Items))
	for _, c := range l.Items {
		out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&c)})
	}
	return out
}

// Reconcile builds the namespace's fleet and writes the cluster's members and desired versions.
func (r *ClusterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var cluster v1.Cluster
	if err := r.Client.Get(ctx, req.NamespacedName, &cluster); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	objs, err := fleetset.List(ctx, r.Client, req.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	set, err := objs.Build(ctx)
	if err != nil {
		msg := err.Error()
		if err := r.fleetsReady(ctx, objs.Fleets, metav1.ConditionFalse, ReasonBuildFailed, msg); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, r.clusterStatus(ctx, &cluster, cluster.Status.Members, metav1.ConditionFalse, ReasonBuildFailed, msg)
	}
	if err := r.fleetsReady(ctx, objs.Fleets, metav1.ConditionTrue, ReasonBuilt, "the namespace's objects build the fleet"); err != nil {
		return ctrl.Result{}, err
	}
	fc, err := set.Cluster(cluster.Name)
	if err != nil {
		return ctrl.Result{}, err
	}
	machines := map[string]*v1.Machine{}
	for i := range objs.Machines {
		machines[objs.Machines[i].Name] = &objs.Machines[i]
	}
	var members []v1.ClusterMember
	var failed []string
	for _, name := range fc.NodeNames() {
		p := fc.Pool(name)
		members = append(members, v1.ClusterMember{Name: name, Pool: p.Name, Address: p.Spec.Machines[name].Address})
		version, reason, msg := desired(fc, name)
		if reason == ReasonNodeConfigFailed {
			failed = append(failed, msg)
		}
		// A Machine of the pool's inline machines that the MachinePool reconciler has not created
		// yet gets its status once it has.
		if m, ok := machines[name]; ok {
			if err := r.machineStatus(ctx, m, version, reason, msg); err != nil {
				return ctrl.Result{}, err
			}
		}
	}
	if len(failed) > 0 {
		return ctrl.Result{}, r.clusterStatus(ctx, &cluster, members, metav1.ConditionFalse, ReasonNodeConfigFailed, strings.Join(failed, "; "))
	}
	return ctrl.Result{}, r.clusterStatus(ctx, &cluster, members, metav1.ConditionTrue, ReasonBuilt, "the fleet builds, and so does each node's config")
}

// desired is the version of the config the controller would deliver to the node, as chalkctl
// computes it: the hash of its documents with every Secret value replaced by the hash of that
// value. Without a version, reason and msg say why.
func desired(fc *fleet.Cluster, node string) (version, reason, msg string) {
	nc, err := fc.Node(node)
	if err != nil {
		return "", ReasonNodeConfigFailed, err.Error()
	}
	for _, d := range nc.Documents {
		spec, _ := d.Object["spec"].(map[string]any)
		if _, ok := spec["sources"]; ok && d.IsSecret() {
			return "", ReasonSecretSources, fmt.Sprintf("the Secret %s takes values from sources, which the controller does not resolve yet", d.Name)
		}
	}
	e, err := config.Encode(nc.Documents)
	if err != nil {
		return "", ReasonNodeConfigFailed, fmt.Sprintf("node %s: %v", node, err)
	}
	return e.Version, ReasonNotObserved, "the controller does not read the config the node runs yet"
}

// machineStatus writes the Machine's desired config version, and its UpToDate condition as
// unknown for the reason.
func (r *ClusterReconciler) machineStatus(ctx context.Context, m *v1.Machine, version, reason, msg string) error {
	before := m.DeepCopy()
	if m.Status.Config == nil {
		m.Status.Config = &v1.MachineConfigVersions{}
	}
	m.Status.Config.Desired = version
	m.Status.ObservedGeneration = m.Generation
	meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{
		Type: v1.ConditionUpToDate, Status: metav1.ConditionUnknown, Reason: reason, Message: msg, ObservedGeneration: m.Generation,
	})
	return patchStatus(ctx, r.Client, m, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}), before.Status, m.Status)
}

// clusterStatus writes the Cluster's members and its Ready condition.
func (r *ClusterReconciler) clusterStatus(ctx context.Context, c *v1.Cluster, members []v1.ClusterMember, status metav1.ConditionStatus, reason, msg string) error {
	before := c.DeepCopy()
	c.Status.ObservedGeneration = c.Generation
	c.Status.Members = members
	meta.SetStatusCondition(&c.Status.Conditions, metav1.Condition{
		Type: v1.ConditionReady, Status: status, Reason: reason, Message: msg, ObservedGeneration: c.Generation,
	})
	return patchStatus(ctx, r.Client, c, client.MergeFrom(before), before.Status, c.Status)
}

// fleetsReady sets the Ready condition of the Fleets.
func (r *ClusterReconciler) fleetsReady(ctx context.Context, fleets []v1.Fleet, status metav1.ConditionStatus, reason, msg string) error {
	for i := range fleets {
		f := &fleets[i]
		before := f.DeepCopy()
		meta.SetStatusCondition(&f.Status.Conditions, metav1.Condition{
			Type: v1.ConditionReady, Status: status, Reason: reason, Message: msg, ObservedGeneration: f.Generation,
		})
		if err := patchStatus(ctx, r.Client, f, client.MergeFrom(before), before.Status, f.Status); err != nil {
			return err
		}
	}
	return nil
}

// patchStatus patches the status of obj, unless it is the status before.
func patchStatus(ctx context.Context, c client.Client, obj client.Object, patch client.Patch, before, after any) error {
	if equality.Semantic.DeepEqual(before, after) {
		return nil
	}
	return c.Status().Patch(ctx, obj, patch)
}
