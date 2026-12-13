// Package controllers holds the controller's reconcilers: MachinePool, which creates the Machines
// of a pool's inline machines; Machine, which labels each Machine with its cluster and reads its
// node into its status; and Cluster, which builds a Cluster from the objects that name it, pins
// its images, keeps its secrets store and writes the members and desired config versions it
// gives.
package controllers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// FieldManager is the field manager of what the controller applies.
const FieldManager = "chalkos-controller"

// Reasons of the conditions the reconcilers set.
const (
	// ReasonMachinesApplied: a pool's Machines match its inline machines.
	ReasonMachinesApplied = "MachinesApplied"
	// ReasonMachineConflict: a Machine of a name a pool lists exists, and the pool does not own it.
	ReasonMachineConflict = "MachineConflict"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machinepools,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machinepools/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machinepools/finalizers,verbs=update
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machines,verbs=get;list;watch;create;update;patch;delete

// MachinePoolReconciler keeps a Machine for each entry of a pool's machines, owned by the pool,
// and deletes the Machines the pool owns but no longer lists.
type MachinePoolReconciler struct {
	Client client.Client
}

// SetupWithManager registers the reconciler. It runs for a change of a pool's spec, of a Machine
// it owns and of a Machine of a name it lists, so that a pool takes a name once a Machine of
// another owner gives it up. A change of a Machine's status alone does not run it.
func (r *MachinePoolReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("machinepool").
		For(&v1.MachinePool{}, specChanged).
		Owns(&v1.Machine{}, builder.WithPredicates(machinePredicate)).
		Watches(&v1.Machine{}, handler.EnqueueRequestsFromMapFunc(r.listing), machineChanged).
		Complete(r)
}

// listing are the pools of the Machine's namespace that list its name.
func (r *MachinePoolReconciler) listing(ctx context.Context, o client.Object) []reconcile.Request {
	var pools v1.MachinePoolList
	if err := r.Client.List(ctx, &pools, client.InNamespace(o.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list the MachinePools of a Machine's namespace")
		return nil
	}
	var out []reconcile.Request
	for _, p := range pools.Items {
		if _, ok := p.Spec.Machines[o.GetName()]; ok {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&p)})
		}
	}
	return out
}

// Reconcile applies the pool's Machines and deletes those it no longer lists. A deleted pool's
// Machines go with it: the garbage collector deletes what it owns, and a pool it deletes in the
// foreground, which waits for them, gets none of them back.
func (r *MachinePoolReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var pool v1.MachinePool
	if err := r.Client.Get(ctx, req.NamespacedName, &pool); err != nil || !pool.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	var machines v1.MachineList
	if err := r.Client.List(ctx, &machines, client.InNamespace(pool.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	existing := map[string]*v1.Machine{}
	for i := range machines.Items {
		existing[machines.Items[i].Name] = &machines.Items[i]
	}
	var conflicts []string
	for _, name := range slices.Sorted(maps.Keys(pool.Spec.Machines)) {
		if m, ok := existing[name]; ok && !metav1.IsControlledBy(m, &pool) {
			conflicts = append(conflicts, name)
			continue
		}
		if err := r.apply(ctx, &pool, name, pool.Spec.Machines[name]); err != nil {
			return ctrl.Result{}, fmt.Errorf("apply Machine %s: %w", name, err)
		}
	}
	for _, m := range machines.Items {
		if _, listed := pool.Spec.Machines[m.Name]; listed || !metav1.IsControlledBy(&m, &pool) {
			continue
		}
		if err := r.Client.Delete(ctx, &m, client.Preconditions{UID: &m.UID}); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, fmt.Errorf("delete Machine %s: %w", m.Name, err)
		}
	}

	ready := metav1.Condition{Type: v1.ConditionReady, Status: metav1.ConditionTrue, Reason: ReasonMachinesApplied,
		Message: fmt.Sprintf("the pool has a Machine for each of its %d machines", len(pool.Spec.Machines)), ObservedGeneration: pool.Generation}
	if len(conflicts) > 0 {
		ready.Status, ready.Reason = metav1.ConditionFalse, ReasonMachineConflict
		ready.Message = fmt.Sprintf("the Machines %s exist, and the pool does not own them; delete them or remove them from machines", strings.Join(conflicts, ", "))
	}
	before := pool.DeepCopy()
	pool.Status.ObservedGeneration = pool.Generation
	meta.SetStatusCondition(&pool.Status.Conditions, ready)
	return ctrl.Result{}, patchStatus(ctx, r.Client, &pool, client.MergeFrom(before), before.Status, pool.Status)
}

// apply applies the Machine of a pool's entry: its spec from the entry, the pool's cluster as its
// clusterRef and label, and the pool as its controller.
func (r *MachinePoolReconciler) apply(ctx context.Context, pool *v1.MachinePool, name string, settings v1.MachineSettings) error {
	spec, err := object(v1.MachineSpec{ClusterRef: pool.Spec.ClusterRef, PoolRef: v1.LocalRef{Name: pool.Name}, MachineSettings: settings})
	if err != nil {
		return err
	}
	u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
	u.SetAPIVersion(v1.GroupVersion.String())
	u.SetKind("Machine")
	u.SetName(name)
	u.SetNamespace(pool.Namespace)
	u.SetLabels(map[string]string{v1.LabelCluster: pool.Spec.ClusterRef.Name})
	yes := true
	u.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: v1.GroupVersion.String(), Kind: "MachinePool", Name: pool.Name, UID: pool.UID,
		Controller: &yes, BlockOwnerDeletion: &yes,
	}})
	return r.Client.Apply(ctx, client.ApplyConfigurationFromUnstructured(u), client.FieldOwner(FieldManager), client.ForceOwnership)
}

// object is v as JSON decodes it into a map, its numbers exact.
func object(v any) (map[string]any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var m map[string]any
	return m, d.Decode(&m)
}
