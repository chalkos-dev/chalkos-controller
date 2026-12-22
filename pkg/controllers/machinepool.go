// Package controllers contains the controller's reconcilers:
//
//   - MachinePool creates the Machines for a pool's inline machines.
//   - Machine installs nodes and reads them into their Machine's status.
//   - Cluster builds a Cluster from the objects that refer to it, pins its images, maintains its
//     secrets store and starts its runs.
//   - Operation runs Operations.
//   - ProvisionClass and Provision create infrastructure and Machines from a resource graph.
package controllers

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// Reasons of the conditions the reconcilers set.
const (
	// ReasonMachinesApplied: the pool's Machines match its inline machines.
	ReasonMachinesApplied = "MachinesApplied"
	// ReasonMachineConflict: a Machine with a name the pool lists exists, but the pool does not own
	// it.
	ReasonMachineConflict = "MachineConflict"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machinepools,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machinepools/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machinepools/finalizers,verbs=update
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machines,verbs=get;list;watch;create;update;patch;delete

// MachinePoolReconciler keeps one Machine, owned by the pool, for each entry in a pool's list, and
// deletes the pool's Machines that have no entry.
type MachinePoolReconciler struct {
	Client client.Client
}

// SetupWithManager registers the reconciler. It runs when a pool's spec changes, or when a Machine
// changes that the pool owns or lists. The latter lets a pool take over a name once another owner's
// Machine is gone. Status changes of Machines do not trigger it.
func (r *MachinePoolReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("machinepool").
		For(&v1.MachinePool{}, specChanged).
		Owns(&v1.Machine{}, builder.WithPredicates(machinePredicate)).
		Watches(&v1.Machine{}, handler.EnqueueRequestsFromMapFunc(r.listing), machineChanged).
		Complete(r)
}

// listing returns requests for the pools in the Machine's namespace that list its name.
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

// Reconcile creates, updates and deletes the pool's Machines to match its list. When the pool
// itself is deleted, it leaves the Machines to the garbage collector and does not create them
// again.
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
		owned, err := r.write(ctx, &pool, existing[name], name, pool.Spec.Machines[name])
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("write Machine %s: %w", name, err)
		}
		if !owned {
			conflicts = append(conflicts, name)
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

// write creates or updates the Machine for a pool's entry. have is the cached Machine with that
// name, or nil. If the Machine exists but does not belong to the pool, write does not change it and
// returns owned as false. This includes a Machine created since the cache was read.
//
// An update uses have's resource version, so it fails if the Machine was changed or created again
// in the meantime.
func (r *MachinePoolReconciler) write(ctx context.Context, pool *v1.MachinePool, have *v1.Machine, name string, settings v1.MachineSettings) (owned bool, err error) {
	want := &v1.Machine{
		ObjectMeta: metav1.ObjectMeta{Namespace: pool.Namespace, Name: name, Labels: map[string]string{v1.LabelCluster: pool.Spec.ClusterRef.Name},
			OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(pool, v1.GroupVersion.WithKind("MachinePool"))}},
		Spec: v1.MachineSpec{ClusterRef: pool.Spec.ClusterRef, PoolRef: v1.LocalRef{Name: pool.Name}, MachineSettings: settings},
	}
	if have == nil {
		if err := r.Client.Create(ctx, want); !apierrors.IsAlreadyExists(err) {
			return true, err
		}
		// The Machine was created after the cache was read, by the pool's last reconcile or by
		// someone else.
		have = &v1.Machine{}
		if err := r.Client.Get(ctx, client.ObjectKeyFromObject(want), have); err != nil {
			return false, err
		}
	}
	if !metav1.IsControlledBy(have, pool) {
		return false, nil
	}
	m := have.DeepCopy()
	m.Spec = want.Spec
	if m.Labels == nil {
		m.Labels = map[string]string{}
	}
	m.Labels[v1.LabelCluster] = pool.Spec.ClusterRef.Name
	if equality.Semantic.DeepEqual(m, have) {
		return true, nil
	}
	return true, r.Client.Update(ctx, m)
}
