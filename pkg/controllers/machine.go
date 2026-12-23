// The comments // --8<-- mark the section the docs include.

package controllers

import (
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machines;machinepools,verbs=get;list;watch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machines,verbs=patch;update
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=operations,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=operations/core.remove,verbs=create
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=operations/core.retire,verbs=create
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=operations/core.disrupt,verbs=create
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=machines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=clusters;machineconfigs,verbs=get;list;watch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reasons of a Machine's AddressKnown, Installed and Ready conditions.
const (
	// ReasonAddress: the machine has an address.
	ReasonAddress = "Address"
	// ReasonNoAddress: the machine has no address yet.
	ReasonNoAddress = "NoAddress"
	// ReasonNoCluster: the Cluster in the machine's clusterRef does not exist.
	ReasonNoCluster = "NoCluster"
	// ReasonNoSecrets: the cluster's secrets store cannot be read.
	ReasonNoSecrets = "NoSecrets"
	// ReasonReachable: the installed node answers with its node certificate.
	ReasonReachable = "Reachable"
	// ReasonUnreachable: nothing answers at the address, or the answer does not come from a node of
	// the cluster.
	ReasonUnreachable = "Unreachable"
	// ReasonOtherNode: the node at the address is another node of the cluster.
	ReasonOtherNode = "OtherNode"
	// ReasonUnknownIdentity: a machine that ran as an installed node now answers with a certificate
	// that the cluster CAs did not issue, and spec.fingerprint is not set.
	ReasonUnknownIdentity = "UnknownIdentity"
	// ReasonInstalled: the node runs chalkos in normal mode.
	ReasonInstalled = "Installed"
	// ReasonSecretsBehind: the node has a newer trust generation than the secrets store.
	ReasonSecretsBehind = "SecretsBehind"
	// ReasonInstalling: the controller is installing the node.
	ReasonInstalling = "Installing"
	// ReasonRebooting: the node accepted the install and is rebooting into it.
	ReasonRebooting = "Rebooting"
)

// FinalizerRemove keeps a deleted Machine until its node has been removed. The Operation
// <machine>-remove does that: it runs the remove phase of the cluster's descriptor and retires the
// node's name.
const FinalizerRemove = "fleet.chalkos.dev/remove"

// Reasons of a deleted Machine's Ready condition.
const (
	// ReasonStillListed: the Machine is deleted, but its pool still lists it inline.
	ReasonStillListed = "StillListed"
	// ReasonRemoving: the Operation <machine>-remove is removing the node.
	ReasonRemoving = "Removing"
	// ReasonRemoveFailed: the Operation <machine>-remove failed.
	ReasonRemoveFailed = "RemoveFailed"
	// ReasonRemoveNameTaken: there is an Operation <machine>-remove, but it does not remove this
	// Machine.
	ReasonRemoveNameTaken = "RemoveNameTaken"
)

// LabelMachine is a label on remove and disrupt Operations with the name of their Machine.
const LabelMachine = "fleet.chalkos.dev/machine"

// LabelMachineUID is a label on remove Operations with the UID of their Machine. It distinguishes
// them from the Operation of an earlier Machine with the same name.
const LabelMachineUID = "fleet.chalkos.dev/machine-uid"

// Timing configures how often and how long the Machine reconciler works on nodes.
type Timing struct {
	// Observe is how often an installed node is read. Retry is how soon to try again after a node
	// could not be reached or a secrets store could not be read.
	Observe, Retry time.Duration
	// Call limits how long reading a node's status may take.
	Call time.Duration
	// Install limits how long an install may take, including the node's image pull.
	Install time.Duration
	// Concurrency is how many Machines are processed at once.
	Concurrency int
}

// MachineReconciler reads the node at each Machine's address into the Machine's status: its image
// and config, its certificate's expiry and its trust generation. It installs nodes that wait in
// maintenance mode. Nodes do not report changes, so each one is read again every Timing.Observe.
//
// It also labels each Machine with the cluster from its clusterRef (fleet.chalkos.dev/cluster),
// whether a pool or a user created it.
type MachineReconciler struct {
	Client client.Client
	// SecretReader is the manager's API reader, which bypasses the cache. It is used for the
	// cluster's secrets store and for the Machine that gets the remove finalizer before an install.
	SecretReader client.Reader
	// Recorder records events about installs: a fingerprint pinned, verified or changed, an install
	// sent or failed, a node installed.
	Recorder events.EventRecorder
	Timing   Timing
	// Observations receives when each installed node was read. It may be nil.
	Observations *Observations
	// RetryAfter is how long to wait after a disrupt Operation failed before creating the next one
	// (--run-retry).
	RetryAfter time.Duration
}

// Observations records when the Machine reconciler last read each installed node and what it found.
// The Cluster reconciler compares this with the end of the cluster's last run, because a drift that
// was read before the run ended may already be fixed.
//
// The Cluster reconciler reads Machines from its cache, which can lag behind. A read therefore only
// counts if the cached Machine shows the same result. Otherwise an old drift could be paired with
// the time of a newer read. A read also only counts for the same UID and address. A Machine that
// was created again or moved to another address counts as unread.
//
// Observations are only kept in memory. After a restart, every node counts as unread until it is
// read again. The entry of a deleted Machine is removed.
type Observations struct {
	mu sync.Mutex
	at map[client.ObjectKey]observation
}

type observation struct {
	uid           types.UID
	address       string
	at            time.Time
	config, image string
	materials     bool
}

// Read is the result of the last read of a Machine's node.
type Read struct {
	// At is when the node was read. It is zero if the node has not been read, or if the read found
	// another config or image than the Machine's status shows.
	At time.Time
	// Unjoined is set if the node had no materials when it was read. It is false if it has not been
	// read.
	Unjoined bool
}

// Of returns the last read of m's node. config and image are the ones shown in m's status.
func (o *Observations) Of(m *v1.Machine, config, image string) Read {
	if o == nil {
		return Read{}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	ob, ok := o.at[client.ObjectKeyFromObject(m)]
	if !ok || ob.uid != m.UID || ob.address != m.Spec.Address {
		return Read{}
	}
	r := Read{Unjoined: !ob.materials}
	if ob.config == config && ob.image == image {
		r.At = ob.at
	}
	return r
}

func (o *Observations) set(m *v1.Machine, at time.Time, config, image string, materials bool) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.at == nil {
		o.at = map[client.ObjectKey]observation{}
	}
	o.at[client.ObjectKeyFromObject(m)] = observation{uid: m.UID, address: m.Spec.Address, at: at, config: config, image: image, materials: materials}
}

// forget removes the entry of the deleted Machine key.
func (o *Observations) forget(key client.ObjectKey) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.at, key)
}

// SetupWithManager registers the reconciler. Besides the Timing intervals, a Machine is reconciled
// when one of these changes:
//
// - its spec, labels or annotations, which include replace and disrupt requests,
// - the spec of its pool,
// - the spec or annotations of its Cluster, or the Cluster's run ends,
// - its remove or disrupt Operation.
//
// Secrets are read past the cache and not watched. An install that waits for a bootstrap client
// therefore reads the Secret again after Timing.Observe.
func (r *MachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("machine").
		WithOptions(controller.Options{MaxConcurrentReconciles: max(r.Timing.Concurrency, 1)}).
		For(&v1.Machine{}, builder.WithPredicates(predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{},
			predicate.AnnotationChangedPredicate{}))).
		Watches(&v1.MachinePool{}, handler.EnqueueRequestsFromMapFunc(r.members), specChanged).
		// The release annotation makes the controller let go of the Cluster's Machines, so
		// annotation changes matter too.
		Watches(&v1.Cluster{}, handler.EnqueueRequestsFromMapFunc(r.members),
			builder.WithPredicates(predicate.Or[client.Object](specOrAnnotations, runEnded))).
		Watches(&v1.Operation{}, handler.EnqueueRequestsFromMapFunc(removes)).
		Complete(r)
}

// runEnded triggers when a Cluster's run ends. The run has changed the config or image of its
// nodes, so they are read immediately and not only at the next observe.
var runEnded = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	return running(e.ObjectOld.(*v1.Cluster)) && !running(e.ObjectNew.(*v1.Cluster))
}}

// running reports whether c's last run is still running.
func running(c *v1.Cluster) bool {
	return c.Status.Run != nil && c.Status.Run.State == string(engine.Running)
}

// members returns requests for the Machines whose poolRef or clusterRef refers to the given pool or
// Cluster.
func (r *MachineReconciler) members(ctx context.Context, o client.Object) []reconcile.Request {
	var l v1.MachineList
	if err := r.Client.List(ctx, &l, client.InNamespace(o.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list the Machines of a namespace")
		return nil
	}
	var out []reconcile.Request
	for _, m := range l.Items {
		ref := m.Spec.PoolRef
		if _, ok := o.(*v1.Cluster); ok {
			ref = m.Spec.ClusterRef
		}
		if ref.Name == o.GetName() {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&m)})
		}
	}
	return out
}

// removes returns a request for the Machine of a remove or disrupt Operation.
func removes(_ context.Context, o client.Object) []reconcile.Request {
	if name := o.GetLabels()[LabelMachine]; name != "" {
		return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
	}
	return nil
}

// Reconcile handles one Machine. For a deleted Machine, it removes the node. Otherwise it sets the
// cluster label, handles replace and disrupt requests, and reads the node or installs it. The
// Machine of an installed node gets the remove finalizer.
//
// If the Cluster has been released, the Machine loses the remove finalizer and its node is not
// read.
func (r *MachineReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var m v1.Machine
	if err := r.Client.Get(ctx, req.NamespacedName, &m); err != nil {
		if apierrors.IsNotFound(err) {
			r.Observations.forget(req.NamespacedName)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !m.DeletionTimestamp.IsZero() {
		switch c, err := r.clusterOf(ctx, &m); {
		case err != nil:
			return ctrl.Result{}, err
		case c != nil && released(c):
			return r.letGo(ctx, &m)
		}
		return r.remove(ctx, &m)
	}
	if changed, err := r.label(ctx, &m); err != nil || changed {
		// The label change triggers another reconcile.
		return ctrl.Result{}, err
	}
	if err := r.replaceIgnored(ctx, &m); err != nil {
		return ctrl.Result{}, err
	}
	disrupt, err := r.disruption(ctx, &m)
	if err != nil {
		return disrupt, err
	}
	result, err := r.observe(ctx, &m)
	result.RequeueAfter = sooner(result.RequeueAfter, disrupt.RequeueAfter)
	return result, err
}

// replaceIgnored handles a replace request on a Machine that no Provision created, which the
// controller cannot replace. It sets the condition Replacement=False/NotProvisioned and records one
// ReplaceIgnored event. The condition is removed when the request is. The Provision reconciler
// handles Machines of a Provision.
func (r *MachineReconciler) replaceIgnored(ctx context.Context, m *v1.Machine) error {
	if m.Labels[api.LabelProvision] != "" {
		return nil
	}
	reason := replaceReason(m)
	have := meta.FindStatusCondition(m.Status.Conditions, api.ConditionReplacement)
	switch {
	case reason == "" && have == nil, reason != "" && have != nil && have.Reason == api.ReplacementNotProvisioned:
		return nil
	case reason != "":
		r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, "ReplaceIgnored", "Replace",
			"no Provision made the machine, so the controller does not replace it (%s)", reason)
	}
	return r.setStatus(ctx, client.ObjectKeyFromObject(m), func(m *v1.Machine) {
		if reason == "" {
			meta.RemoveStatusCondition(&m.Status.Conditions, api.ConditionReplacement)
			return
		}
		condition(m, api.ConditionReplacement, metav1.ConditionFalse, api.ReplacementNotProvisioned, "no Provision made the machine; replace it by hand")
	})
}

// remove removes the node of a deleted Machine and then lets the Machine go. It creates the
// Operation <machine>-remove, which runs the remove phase of the cluster and retires the node's
// name, and drops the finalizer once the Operation has succeeded.
//
// There are some special cases:
//
//   - While the pool lists the Machine inline, remove waits, unless the pool is being deleted too.
//   - If the node was never seen as installed, for example because the Machine was deleted while the
//     node rebooted into its install, the Operation only retires the name. The node never ran in the
//     cluster, so the remove phase would find nothing to do.
//   - If the Cluster is gone, there is no store to retire the name in, and the Machine goes
//     immediately.
//   - If the Operation failed, the operator can delete it to try again. It is then created again.
func (r *MachineReconciler) remove(ctx context.Context, m *v1.Machine) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(m, FinalizerRemove) {
		return ctrl.Result{}, nil
	}
	key := client.ObjectKeyFromObject(m)
	removing := func(reason, msg string) error {
		return r.setStatus(ctx, key, func(m *v1.Machine) {
			m.Status.Phase = v1.MachineRemoving
			condition(m, v1.ConditionReady, metav1.ConditionFalse, reason, msg)
		})
	}
	var pool v1.MachinePool
	switch err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.PoolRef.Name}, &pool); {
	case err == nil:
		// With foreground deletion, a pool stays and still lists its machines until its Machines
		// are gone.
		if _, listed := pool.Spec.Machines[m.Name]; listed && pool.DeletionTimestamp.IsZero() {
			return ctrl.Result{}, removing(ReasonStillListed,
				fmt.Sprintf("MachinePool %s still lists the machine; remove it from the pool's machines, and the controller removes the node", pool.Name))
		}
	case !apierrors.IsNotFound(err):
		return ctrl.Result{}, err
	}
	var c v1.Cluster
	switch err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.ClusterRef.Name}, &c); {
	case apierrors.IsNotFound(err):
		r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, "NameNotRetired", "Remove",
			"the Cluster %s is gone, so no secrets store is left to retire the name %s in", m.Spec.ClusterRef.Name, m.Name)
		controllerutil.RemoveFinalizer(m, FinalizerRemove)
		return ctrl.Result{}, r.Client.Update(ctx, m)
	case err != nil:
		return ctrl.Result{}, err
	}
	name := m.Name + "-remove"
	var op v1.Operation
	switch err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: name}, &op); {
	case err == nil && earlierRemoval(&op, m):
		// The Operation belongs to an earlier Machine with the same name, for example of another
		// Cluster, and did not remove this Machine's node. Delete it. The next reconcile creates
		// this Machine's own.
		r.Recorder.Eventf(m, &op, corev1.EventTypeNormal, "StaleRemoveDeleted", "Remove", "deleted Operation %s of an earlier Machine %s", name, m.Name)
		return ctrl.Result{RequeueAfter: r.Timing.Retry}, client.IgnoreNotFound(r.Client.Delete(ctx, &op, client.Preconditions{UID: &op.UID}))
	case err == nil && !ownRemoval(&op, m):
		// The name is taken by an Operation that must not be deleted: an earlier Machine's removal
		// that has not ended, or an Operation that is not one of the controller's removals.
		return ctrl.Result{RequeueAfter: r.Timing.Retry}, removing(ReasonRemoveNameTaken,
			fmt.Sprintf("Operation %s exists and does not remove this Machine; the controller creates the Machine's own once it is an ended removal of an earlier Machine, or gone", name))
	case apierrors.IsNotFound(err):
		op = v1.Operation{
			ObjectMeta: metav1.ObjectMeta{Namespace: m.Namespace, Name: name,
				Labels: map[string]string{LabelMachine: m.Name, LabelMachineUID: string(m.UID), ops.LabelCreatedBy: ops.CreatedBy}},
			Spec: v1.OperationSpec{ClusterRef: m.Spec.ClusterRef, Remove: &v1.NameOperation{Name: m.Name}},
		}
		if !ranInstalled(m) {
			op.Spec.Remove = nil
			op.Spec.Revoke = &v1.RevokeOperation{Name: m.Name, Retire: true, Reason: "its Machine was deleted before the node ran installed"}
		}
		if err := controllerutil.SetOwnerReference(&c, &op, r.Client.Scheme()); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.Client.Create(ctx, &op); err != nil {
			return ctrl.Result{}, err
		}
		r.Recorder.Eventf(m, &op, corev1.EventTypeNormal, ReasonRemoving, "Remove", "removing the node through Operation %s", name)
	case err != nil:
		return ctrl.Result{}, err
	}
	switch op.Status.Phase {
	case v1.OperationSucceeded:
		controllerutil.RemoveFinalizer(m, FinalizerRemove)
		return ctrl.Result{}, r.Client.Update(ctx, m)
	case v1.OperationFailed:
		return ctrl.Result{}, removing(ReasonRemoveFailed, fmt.Sprintf("Operation %s failed; delete it to try again", name))
	}
	return ctrl.Result{}, removing(ReasonRemoving, fmt.Sprintf("Operation %s removes the node", name))
}

// removalOf reports whether op is a removal that the controller created for a Machine with m's
// name: a remove or a retire.
func removalOf(op *v1.Operation, m *v1.Machine) bool {
	return op.Labels[ops.LabelCreatedBy] == ops.CreatedBy &&
		(op.Spec.Remove != nil && op.Spec.Remove.Name == m.Name ||
			op.Spec.Revoke != nil && op.Spec.Revoke.Retire && op.Spec.Revoke.Name == m.Name)
}

// ownRemoval reports whether op is the removal of m itself, with m's UID and Cluster.
func ownRemoval(op *v1.Operation, m *v1.Machine) bool {
	return removalOf(op, m) && op.Labels[LabelMachineUID] == string(m.UID) && op.Spec.ClusterRef.Name == m.Spec.ClusterRef.Name
}

// earlierRemoval reports whether op is the removal of an earlier Machine with m's name, and has
// succeeded or failed.
func earlierRemoval(op *v1.Operation, m *v1.Machine) bool {
	uid, labelled := op.Labels[LabelMachineUID]
	ended := op.Status.Phase == v1.OperationSucceeded || op.Status.Phase == v1.OperationFailed
	return labelled && uid != string(m.UID) && removalOf(op, m) && ended
}

// clusterOf returns the Machine's Cluster, or nil if it does not exist.
func (r *MachineReconciler) clusterOf(ctx context.Context, m *v1.Machine) (*v1.Cluster, error) {
	var c v1.Cluster
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.ClusterRef.Name}, &c); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return &c, nil
}

// letGo drops the remove finalizer of a deleted Machine of a released Cluster. The Machine then
// goes without a remove phase, and its name is not retired.
//
// If the Machine's own remove Operation is still waiting, for example because the cluster was
// paused, it is deleted. If it is running, letGo waits for it to end. An unfinished Operation that
// has the name but does not remove this Machine is not touched, and the Machine waits until it has
// ended or is gone.
func (r *MachineReconciler) letGo(ctx context.Context, m *v1.Machine) (ctrl.Result, error) {
	if !controllerutil.ContainsFinalizer(m, FinalizerRemove) {
		return ctrl.Result{}, nil
	}
	name := m.Name + "-remove"
	var op v1.Operation
	switch err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: name}, &op); {
	case apierrors.IsNotFound(err):
	case err != nil:
		return ctrl.Result{}, err
	case op.Status.Phase == v1.OperationSucceeded || op.Status.Phase == v1.OperationFailed:
	case !ownRemoval(&op, m):
		return ctrl.Result{RequeueAfter: r.Timing.Retry}, r.setStatus(ctx, client.ObjectKeyFromObject(m), func(m *v1.Machine) {
			m.Status.Phase = v1.MachineRemoving
			condition(m, v1.ConditionReady, metav1.ConditionFalse, ReasonRemoveNameTaken,
				fmt.Sprintf("Operation %s exists and does not remove this Machine; the Machine goes once it ended or is gone", name))
		})
	case op.Status.Phase == v1.OperationRunning:
		// A change of the Operation triggers another reconcile.
		return ctrl.Result{}, nil
	default:
		if err := r.Client.Delete(ctx, &op, client.Preconditions{UID: &op.UID}); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	controllerutil.RemoveFinalizer(m, FinalizerRemove)
	return ctrl.Result{}, r.Client.Update(ctx, m)
}

// label sets the Machine's cluster label from its clusterRef and reports whether it changed.
func (r *MachineReconciler) label(ctx context.Context, m *v1.Machine) (bool, error) {
	cluster := m.Spec.ClusterRef.Name
	if have, ok := m.Labels[v1.LabelCluster]; ok && have == cluster {
		return false, nil
	}
	before := m.DeepCopy()
	if m.Labels == nil {
		m.Labels = map[string]string{}
	}
	m.Labels[v1.LabelCluster] = cluster
	return true, r.Client.Patch(ctx, m, client.MergeFrom(before))
}

// observe reads the Machine's node into its status, or installs the node if it waits in maintenance
// mode.
func (r *MachineReconciler) observe(ctx context.Context, m *v1.Machine) (ctrl.Result, error) {
	key := client.ObjectKeyFromObject(m)
	if m.Spec.Address == "" {
		return ctrl.Result{}, r.setStatus(ctx, key, func(m *v1.Machine) {
			m.Status.Phase = cmp.Or(m.Status.Phase, v1.MachinePending)
			condition(m, v1.ConditionAddressKnown, metav1.ConditionFalse, ReasonNoAddress, "the machine has no address yet")
		})
	}
	again := ctrl.Result{RequeueAfter: r.Timing.Retry}
	notReady := func(reason, msg string) error {
		return r.setStatus(ctx, key, func(m *v1.Machine) {
			m.Status.Phase = cmp.Or(m.Status.Phase, v1.MachinePending)
			condition(m, v1.ConditionAddressKnown, metav1.ConditionTrue, ReasonAddress, "the machine has an address")
			condition(m, v1.ConditionReady, metav1.ConditionFalse, reason, msg)
		})
	}
	// unreached is for a node that was not reached or answered as another node. It sets the phase
	// Unreachable and keeps the rest of the status from the last read.
	unreached := func(reason, msg string) error {
		return r.setStatus(ctx, key, func(m *v1.Machine) {
			m.Status.Phase = v1.MachineUnreachable
			condition(m, v1.ConditionAddressKnown, metav1.ConditionTrue, ReasonAddress, "the machine has an address")
			condition(m, v1.ConditionReady, metav1.ConditionFalse, reason, msg)
		})
	}
	var c v1.Cluster
	switch err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.ClusterRef.Name}, &c); {
	case apierrors.IsNotFound(err):
		return ctrl.Result{}, notReady(ReasonNoCluster, fmt.Sprintf("the Cluster %s that clusterRef names does not exist", m.Spec.ClusterRef.Name))
	case err != nil:
		return ctrl.Result{}, err
	}
	if released(&c) {
		// The Cluster has been released, so do not read the node, and drop the finalizer so that
		// deleting the Machine does not remove the node.
		if controllerutil.RemoveFinalizer(m, FinalizerRemove) {
			return ctrl.Result{}, r.Client.Update(ctx, m)
		}
		return ctrl.Result{}, nil
	}
	store, err := secretsourcekube.LoadStore(ctx, r.SecretReader, &c)
	if err != nil {
		return again, notReady(ReasonNoSecrets, err.Error())
	}
	// The admin certificate is only used for this reconcile and never stored.
	cert, err := sdk.AdminCertificate(store.Secrets, node.ClientName, time.Now())
	if err != nil {
		return ctrl.Result{}, err
	}
	octx, cancel := context.WithTimeout(ctx, r.Timing.Call)
	read := time.Now()
	o, err := node.Observe(octx, m.Spec.Address, store.Secrets, m.Name, cert)
	cancel()
	switch {
	case err == nil:
		// Record the read before writing the status, because that write triggers a Cluster
		// reconcile that needs it.
		r.Observations.set(m, read, o.Running, o.RootHash, o.Materials)
		// The node has a certificate for its name. Add the finalizer before the status says
		// Installed, so that a Machine deleted from then on waits until its name is retired. If the
		// controller installed the node, the finalizer is already there. This update changes
		// neither the generation nor the labels, so it does not trigger another reconcile.
		if controllerutil.AddFinalizer(m, FinalizerRemove) {
			if err := r.Client.Update(ctx, m); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{RequeueAfter: r.Timing.Observe}, r.observed(ctx, m, o, store.Secrets.TrustGeneration, c.Status.Run)
	case errors.Is(err, sdk.ErrOtherNode):
		return ctrl.Result{RequeueAfter: r.Timing.Observe}, unreached(ReasonOtherNode, err.Error())
	}
	// --8<-- [start:not-installed]
	unknown, isUnknown := node.UnknownCertificate(err)
	switch {
	case !errors.Is(err, sdk.ErrNotInstalled) && !isUnknown:
		return ctrl.Result{RequeueAfter: r.backoff(m, v1.ConditionReady, ReasonUnreachable)}, unreached(ReasonUnreachable, err.Error())
	case isUnknown && ranInstalled(m) && m.Spec.Fingerprint == "":
		// Do not install, even if the server says that it is in maintenance mode: this may be
		// another server at the node's address, and it would get the node's credentials.
		msg := unknownIdentity(m.Spec.Address, unknown)
		if c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionReady); c == nil || c.Reason != ReasonUnknownIdentity {
			r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, ReasonUnknownIdentity, "Observe", "%s", msg)
		}
		return ctrl.Result{RequeueAfter: r.Timing.Observe}, unreached(ReasonUnknownIdentity, msg)
	}
	// There are two ways to get here. Either the node said that it is in maintenance mode, over an
	// unverified connection, so anyone at the address could have said it. Or it presented a
	// certificate that the cluster CAs did not issue. That happens in maintenance mode if the image
	// has a Bootstrap CA, because the node then refuses the admin certificate even for this call.
	//
	// node.Install protects against another server. It pins the node's fingerprint with
	// sdk.DialMaintenance and records it before it sends anything. If spec.fingerprint is set, it
	// is pinned before the first call.
	return r.maintenance(ctx, m, &c, store, cert)
	// --8<-- [end:not-installed]
}

// ranInstalled reports whether the controller has ever read m's node as an installed node of its
// cluster. Only such a read records the root hash and the certificate's expiry. The fingerprint in
// status.os proves nothing, because it is already set when an install is prepared.
func ranInstalled(m *v1.Machine) bool {
	return m.Status.OS != nil && (m.Status.OS.RootHash != "" || m.Status.OS.CertificateNotAfter != nil)
}

// unknownIdentity returns the message for a server that presents cert, which the cluster CAs did
// not issue, at the address addr of an installed node.
func unknownIdentity(addr string, cert *x509.Certificate) string {
	what := "a certificate"
	if cert != nil {
		what = fmt.Sprintf("a certificate of fingerprint %s issued by %s", pki.Fingerprint(cert.Raw), cmp.Or(cert.Issuer.CommonName, cert.Issuer.String()))
	}
	return fmt.Sprintf("the server at %s, the address of an installed node, presents %s, which the cluster CAs did not issue; "+
		"the controller sends it no install, since another server would get the node's credentials. "+
		"If the node was wiped and waits in maintenance mode, set spec.fingerprint to the fingerprint its console shows", addr, what)
}

// maintenance installs a node that waits in maintenance mode, unless its cluster is paused.
func (r *MachineReconciler) maintenance(ctx context.Context, m *v1.Machine, c *v1.Cluster, store *secretsourcekube.Store, cert *tls.Certificate) (ctrl.Result, error) {
	key := client.ObjectKeyFromObject(m)
	again := ctrl.Result{RequeueAfter: r.Timing.Retry}
	if c.Spec.Paused {
		const msg = "the node waits in maintenance mode; its cluster is paused, so the controller does not install it"
		return again, r.setStatus(ctx, key, func(m *v1.Machine) {
			m.Status.Phase = v1.MachineMaintenance
			condition(m, v1.ConditionAddressKnown, metav1.ConditionTrue, ReasonAddress, "the machine has an address")
			condition(m, v1.ConditionInstalled, metav1.ConditionFalse, ReasonPaused, msg)
			condition(m, v1.ConditionReady, metav1.ConditionFalse, ReasonPaused, msg)
		})
	}
	objs, err := kube.List(ctx, r.Client, m.Namespace, c.Name)
	if err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	// Install the pinned image. If there is no pin yet, the tag from the spec is used.
	objs.Cluster = *c
	pinned(&objs)
	fc, err := objs.Build(ctx, fleet.Options{Registry: registryReader(ctx, r.SecretReader, c)})
	if err != nil {
		return again, r.installFailed(ctx, m, &node.Error{Reason: ReasonBuildFailed, Message: "the cluster's objects do not build it: " + err.Error()})
	}
	if fc.Pool(m.Name) == nil {
		return ctrl.Result{RequeueAfter: r.Timing.Observe}, r.installFailed(ctx, m, &node.Error{Reason: ReasonNotInCluster, Permanent: true,
			Message: fmt.Sprintf("the machine is no node of cluster %s", c.Name)})
	}
	clients, err := bootstrapClients(ctx, r.SecretReader, c, time.Now())
	if err != nil {
		return r.failed(ctx, m, err)
	}
	ictx, cancel := context.WithTimeout(ctx, r.Timing.Install)
	defer cancel()
	err = node.Install(ictx, node.InstallRequest{
		Address: m.Spec.Address, Node: m.Name,
		Cluster: deliver.NewCluster(fc, nil, secretsourcekube.New(ctx, r.SecretReader, m.Namespace)),
		Secrets: store.Secrets, Certificate: cert, BootstrapClients: clients,
		Presented: func(b node.BootstrapClient) {
			r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "BootstrapClientAccepted", "Install",
				"the node accepts installers of the Bootstrap CA %s: presented the bootstrap client %s of the Secret %s",
				b.Certificate.Leaf.Issuer.CommonName, b.Certificate.Leaf.Subject.CommonName, b.Secret)
		},
		Fingerprint: m.Spec.Fingerprint, DialTimeout: r.Timing.Call,
		Pinned:  func(ctx context.Context, fp string) error { return r.pinned(ctx, m, fp) },
		Recheck: func(ctx context.Context) error { return store.Unchanged(ctx, r.SecretReader, c) },
		// From here on the node may have a certificate for its name, even if the install fails
		// halfway. A deleted Machine must then wait until its name is retired, so it gets the
		// finalizer now. If the install stopped earlier, the Machine has no finalizer and goes
		// immediately.
		Sending: func(ctx context.Context) error { return holdForRemoval(ctx, r.Client, r.SecretReader, m) },
		Warn: func(w string) {
			r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, "InstallWarning", "Install", "%s", w)
		},
	})
	if err == nil {
		const msg = "the node accepted the install and reboots into the installed image"
		r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "InstallSent", "Install", msg)
		return again, r.setStatus(ctx, key, func(m *v1.Machine) {
			m.Status.Phase = v1.MachineInstalling
			condition(m, v1.ConditionInstalled, metav1.ConditionFalse, ReasonRebooting, msg)
			condition(m, v1.ConditionReady, metav1.ConditionFalse, ReasonRebooting, msg)
		})
	}
	return r.failed(ctx, m, err)
}

// failed writes the failed install of m to its status and records an event if the reason is new. A
// permanent *node.Error is tried again after Timing.Observe, any other *node.Error with backoff.
// All other errors come from the API server and are returned.
func (r *MachineReconciler) failed(ctx context.Context, m *v1.Machine, err error) (ctrl.Result, error) {
	var e *node.Error
	switch {
	case errors.As(err, &e):
		// Record one event per failure, not per attempt: m still has the condition of the last
		// attempt.
		if c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionInstalled); c == nil || c.Reason != e.Reason {
			r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, "InstallFailed", "Install", "%s: %s", e.Reason, e.Message)
		}
		if e.Permanent {
			return ctrl.Result{RequeueAfter: r.Timing.Observe}, r.installFailed(ctx, m, e)
		}
		return ctrl.Result{RequeueAfter: r.backoff(m, v1.ConditionInstalled, e.Reason)}, r.installFailed(ctx, m, e)
	default:
		// An error of the API server, for example from writing the pinned fingerprint.
		return ctrl.Result{}, err
	}
}

// holdForRemoval puts the remove finalizer on the Machine m before its install is sent. It reads m
// past the cache and fails if m is being deleted or was replaced by another Machine of the same
// name. The resourceVersion of the write catches a replacement in between; after a conflict it
// reads m again.
func holdForRemoval(ctx context.Context, c client.Client, reader client.Reader, m *v1.Machine) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var now v1.Machine
		if err := reader.Get(ctx, client.ObjectKeyFromObject(m), &now); err != nil {
			return fmt.Errorf("read the Machine %s before its install: %w", m.Name, err)
		}
		switch {
		case now.UID != m.UID:
			return fmt.Errorf("the Machine %s was replaced while its install was prepared; the install is not sent", m.Name)
		case !now.DeletionTimestamp.IsZero():
			return fmt.Errorf("the Machine %s was deleted while its install was prepared; the install is not sent", m.Name)
		}
		before := now.DeepCopy()
		if !controllerutil.AddFinalizer(&now, FinalizerRemove) {
			return nil
		}
		return c.Patch(ctx, &now, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
	})
}

// pinned records the certificate fingerprint for the install of m, before anything is sent to the
// node. An event says why it was trusted: it matches spec.fingerprint, it is the first one seen, or
// the node has made a new certificate.
func (r *MachineReconciler) pinned(ctx context.Context, m *v1.Machine, fp string) error {
	recorded := ""
	if m.Status.OS != nil {
		recorded = m.Status.OS.Fingerprint
	}
	switch {
	case m.Spec.Fingerprint != "":
		if recorded != fp {
			r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "FingerprintVerified", "Install",
				"the node presents the certificate fingerprint %s, which spec.fingerprint names", fp)
		}
	case recorded == "":
		r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "FingerprintPinned", "Install",
			"trusted the node's certificate fingerprint %s on first use; compare it with the node's console", fp)
	case recorded != fp:
		r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, "FingerprintChanged", "Install",
			"the node presents the certificate fingerprint %s where %s was recorded; a node in maintenance mode makes a new certificate each time it boots; compare it with the node's console", fp, recorded)
	}
	return r.setStatus(ctx, client.ObjectKeyFromObject(m), func(m *v1.Machine) {
		if m.Status.OS == nil {
			m.Status.OS = &v1.MachineOS{}
		}
		m.Status.OS.Fingerprint = fp
		m.Status.Phase = v1.MachineInstalling
		condition(m, v1.ConditionAddressKnown, metav1.ConditionTrue, ReasonAddress, "the machine has an address")
		condition(m, v1.ConditionInstalled, metav1.ConditionFalse, ReasonInstalling, "installing the node from maintenance mode")
		condition(m, v1.ConditionReady, metav1.ConditionFalse, ReasonInstalling, "installing the node from maintenance mode")
	})
}

// installFailed writes a failed install to the status. The phase depends on the error:
//
// - Failed if it is permanent.
// - Unreachable if the node was not reached.
// - Unchanged if the node answered in normal mode. The next read then observes it.
// - Maintenance in all other cases.
func (r *MachineReconciler) installFailed(ctx context.Context, m *v1.Machine, e *node.Error) error {
	return r.setStatus(ctx, client.ObjectKeyFromObject(m), func(m *v1.Machine) {
		switch {
		case e.Permanent:
			m.Status.Phase = v1.MachineFailed
		case e.Reason == node.ReasonUnreachable:
			m.Status.Phase = v1.MachineUnreachable
		case e.Reason == node.ReasonNormalMode:
			m.Status.Phase = cmp.Or(m.Status.Phase, v1.MachinePending)
		default:
			m.Status.Phase = v1.MachineMaintenance
		}
		condition(m, v1.ConditionAddressKnown, metav1.ConditionTrue, ReasonAddress, "the machine has an address")
		condition(m, v1.ConditionInstalled, metav1.ConditionFalse, e.Reason, e.Message)
		condition(m, v1.ConditionReady, metav1.ConditionFalse, e.Reason, e.Message)
	})
}

// --8<-- [start:backoff]

// backoff returns how long to wait before trying m's node again after a failure, which is recorded
// in the condition typ with reason. The first wait is Timing.Retry. After that it is as long as the
// condition has existed, so it doubles with each failure, up to Timing.Observe. Dead nodes and
// installs that keep failing therefore take up less and less of the workers' time.
func (r *MachineReconciler) backoff(m *v1.Machine, typ, reason string) time.Duration {
	c := meta.FindStatusCondition(m.Status.Conditions, typ)
	if c == nil || c.Reason != reason {
		return r.Timing.Retry
	}
	return min(max(time.Since(c.LastTransitionTime.Time), r.Timing.Retry), max(r.Timing.Observe, r.Timing.Retry))
}

// --8<-- [end:backoff]

// observed writes what the installed node reported to the Machine's status. store is the trust
// generation of the secrets store. If the node has a newer one, the store is an outdated copy. run
// is the cluster's last run. While it changes the node, the phase is Updating.
func (r *MachineReconciler) observed(ctx context.Context, machine *v1.Machine, o node.Observation, store uint64, run *v1.ClusterRun) error {
	installed := false
	err := r.setStatus(ctx, client.ObjectKeyFromObject(machine), func(m *v1.Machine) {
		// Check whether the controller has just installed this node. The phase may have changed to
		// Unreachable during the reboot, so use the Installed condition.
		c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionInstalled)
		installed = c != nil && (c.Reason == ReasonInstalling || c.Reason == ReasonRebooting)
		m.Status.Phase = v1.MachineRunning
		if updating(m.Status.Update, run) {
			m.Status.Phase = v1.MachineUpdating
		}
		if m.Status.OS == nil {
			m.Status.OS = &v1.MachineOS{}
		}
		mos := m.Status.OS
		mos.RootHash, mos.StagedRootHash, mos.TrustGeneration = o.RootHash, o.StagedRootHash, int64(o.TrustGeneration)
		mos.CertificateNotAfter, mos.CertificateRenewAt = timeOrNil(o.CertificateNotAfter), timeOrNil(o.CertificateRenewAt)
		if m.Status.Config == nil {
			m.Status.Config = &v1.MachineConfigVersions{}
		}
		m.Status.Config.Running, m.Status.Config.Staged = o.Running, o.Staged
		condition(m, v1.ConditionAddressKnown, metav1.ConditionTrue, ReasonAddress, "the machine has an address")
		condition(m, v1.ConditionInstalled, metav1.ConditionTrue, ReasonInstalled, "the node runs chalkos in normal mode")
		if o.TrustGeneration > store {
			condition(m, v1.ConditionReady, metav1.ConditionFalse, ReasonSecretsBehind, fmt.Sprintf(
				"the node holds trust generation %d, newer than the secrets store's %d: the store is an older copy; restore the newer one", o.TrustGeneration, store))
		} else {
			condition(m, v1.ConditionReady, metav1.ConditionTrue, ReasonReachable, "the node answers with its node certificate")
		}
	})
	if err == nil && installed {
		r.Recorder.Eventf(machine, nil, corev1.EventTypeNormal, "Installed", "Observe", "the node runs its installed image %s", short(o.RootHash))
	}
	return err
}

// setStatus changes the Machine's status with setMachineStatus.
func (r *MachineReconciler) setStatus(ctx context.Context, key client.ObjectKey, change func(*v1.Machine)) error {
	return setMachineStatus(ctx, r.Client, key, change)
}

// setMachineStatus reads the Machine, applies change to its status and writes it if it differs. If
// the desired config is known, it also updates the UpToDate condition. It retries after a conflict,
// which is normal because both the Cluster and the Machine reconciler write this status.
func setMachineStatus(ctx context.Context, c client.Client, key client.ObjectKey, change func(*v1.Machine)) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var m v1.Machine
		if err := c.Get(ctx, key, &m); err != nil {
			return client.IgnoreNotFound(err)
		}
		before := m.DeepCopy()
		change(&m)
		if desiredKnown(&m) {
			meta.SetStatusCondition(&m.Status.Conditions, upToDate(&m))
		}
		return patchStatus(ctx, c, &m, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}), before.Status, m.Status)
	})
}

// condition sets a condition on the Machine for its current generation.
func condition(m *v1.Machine, typ string, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: typ, Status: status, Reason: reason, Message: msg, ObservedGeneration: m.Generation})
}

// timeOrNil returns t rounded to seconds for a Machine's status, or nil if t is zero.
func timeOrNil(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	mt := metav1.NewTime(t).Rfc3339Copy()
	return &mt
}
