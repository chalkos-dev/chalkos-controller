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
	// ReasonNoCluster: the Cluster the machine's clusterRef names does not exist.
	ReasonNoCluster = "NoCluster"
	// ReasonNoSecrets: the cluster's secrets store cannot be read.
	ReasonNoSecrets = "NoSecrets"
	// ReasonReachable: the installed node answers with its node certificate.
	ReasonReachable = "Reachable"
	// ReasonUnreachable: the node does not answer, or not as a node of the cluster.
	ReasonUnreachable = "Unreachable"
	// ReasonOtherNode: the node at the address is another node of the cluster.
	ReasonOtherNode = "OtherNode"
	// ReasonUnknownIdentity: a machine that ran as an installed node answers with a certificate
	// the cluster CAs did not issue, and spec.fingerprint does not name it.
	ReasonUnknownIdentity = "UnknownIdentity"
	// ReasonInstalled: the node runs chalkos in normal mode.
	ReasonInstalled = "Installed"
	// ReasonSecretsBehind: the node holds a newer trust generation than the secrets store.
	ReasonSecretsBehind = "SecretsBehind"
	// ReasonInstalling: the controller is installing the node.
	ReasonInstalling = "Installing"
	// ReasonRebooting: the node accepted the install and reboots into it.
	ReasonRebooting = "Rebooting"
)

// FinalizerRemove holds an installed Machine that is deleted until its node's removal ran: the
// remove phase of its cluster's descriptor and its name retired, through the Operation
// <machine>-remove.
const FinalizerRemove = "fleet.chalkos.dev/remove"

// Reasons of a deleted Machine's Ready condition.
const (
	// ReasonStillListed: a deleted Machine whose pool still lists it inline.
	ReasonStillListed = "StillListed"
	// ReasonRemoving: the Operation <machine>-remove removes the node.
	ReasonRemoving = "Removing"
	// ReasonRemoveFailed: the Operation <machine>-remove failed.
	ReasonRemoveFailed = "RemoveFailed"
	// ReasonRemoveNameTaken: an Operation <machine>-remove exists that does not remove the
	// Machine.
	ReasonRemoveNameTaken = "RemoveNameTaken"
)

// LabelMachine is the label of a remove or disrupt Operation: the Machine it acts on.
const LabelMachine = "fleet.chalkos.dev/machine"

// LabelMachineUID is the label of a remove Operation: the UID of the Machine it acts on, which
// tells it from the Operation of an earlier Machine of the same name.
const LabelMachineUID = "fleet.chalkos.dev/machine-uid"

// Timing is how often and how long the Machine reconciler works on nodes.
type Timing struct {
	// Observe is how often it reads an installed node; Retry how soon it tries again a node it
	// could not reach or a secrets store it could not read.
	Observe, Retry time.Duration
	// Call bounds a read of a node's status.
	Call time.Duration
	// Install bounds an install, the node's pull of its image included.
	Install time.Duration
	// Concurrency is how many Machines it works on at once.
	Concurrency int
}

// MachineReconciler labels each Machine with its cluster, fleet.chalkos.dev/cluster, from its
// clusterRef: a Machine written by hand as well as one its pool created. It reads the node at the
// Machine's address into its status: the image and config it runs, its certificate's expiry and its trust generation. A node
// that waits in maintenance mode it installs. Nodes do not push, so it reads each node again
// every Timing.Observe.
type MachineReconciler struct {
	Client client.Client
	// SecretReader reads past the cache: the manager's API reader. It reads the cluster's
	// secrets store, and the Machine an install puts the remove finalizer on.
	SecretReader client.Reader
	// Recorder records what installs do: a fingerprint pinned, verified or changed, an install
	// sent or failed, a node installed.
	Recorder events.EventRecorder
	Timing   Timing
	// Observations hear when it read each installed node; nil drops them.
	Observations *Observations
	// RetryAfter is how long a failed disrupt Operation stays before the next one is created:
	// --run-retry.
	RetryAfter time.Duration
}

// Observations are when the Machine reconciler last read each installed node, by Machine, and
// what it found, which the Cluster reconciler compares with the end of the cluster's last run: a
// drift read before a run ended may be one the run removed. A read counts once the Machine the
// Cluster reconciler reads, from its cache, shows what it found, so a cache that lags behind the
// read never pairs an older drift with the newer time. A read counts only for the Machine it was
// made for, of its UID and address: a Machine created again under the name, or moved to another
// address, counts as unread. They live in memory, and a deleted Machine's read goes: after a
// restart, each node counts as unread until the Machine reconciler reads it again.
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

// Read is what the last read of a Machine's node found.
type Read struct {
	// At is when the node was read, when that read found the config and image the Machine's
	// status shows; zero otherwise, and before it was read.
	At time.Time
	// Unjoined is set when the read found the node holding no materials; false before it was read.
	Unjoined bool
}

// Of is the last read of the node of m, whose status shows the config and image.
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

// forget drops the read of the Machine key, which is gone.
func (o *Observations) forget(key client.ObjectKey) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.at, key)
}

// SetupWithManager registers the reconciler. It runs for a change of a Machine's spec, labels or
// annotations, which carry its replace and disrupt requests, for each Machine of a pool when its
// spec changes, of a Cluster when its spec or annotations change or its run ends, for the Machine
// of a remove or disrupt Operation when that changes, and again after each Timing interval. It
// reads Secrets past the cache and does not watch them: an install that waits on a bootstrap
// client tries again after Timing.Observe and then reads the Secret anew.
func (r *MachineReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		Named("machine").
		WithOptions(controller.Options{MaxConcurrentReconciles: max(r.Timing.Concurrency, 1)}).
		For(&v1.Machine{}, builder.WithPredicates(predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, predicate.LabelChangedPredicate{},
			predicate.AnnotationChangedPredicate{}))).
		Watches(&v1.MachinePool{}, handler.EnqueueRequestsFromMapFunc(r.members), specChanged).
		// The release annotation lets go of the Cluster's Machines, so its change counts too.
		Watches(&v1.Cluster{}, handler.EnqueueRequestsFromMapFunc(r.members),
			builder.WithPredicates(predicate.Or[client.Object](specOrAnnotations, runEnded))).
		Watches(&v1.Operation{}, handler.EnqueueRequestsFromMapFunc(removes)).
		Complete(r)
}

// runEnded passes a change of a Cluster whose run stopped running: the nodes it changed run
// another config or image now, which their Machines show once the reconciler read the nodes again,
// so it reads them at once instead of at their next observe.
var runEnded = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	return running(e.ObjectOld.(*v1.Cluster)) && !running(e.ObjectNew.(*v1.Cluster))
}}

// running reports whether c's last run runs.
func running(c *v1.Cluster) bool {
	return c.Status.Run != nil && c.Status.Run.State == string(engine.Running)
}

// members are the Machines whose poolRef names the pool, or whose clusterRef names the Cluster.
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

// removes is the Machine a remove or disrupt Operation acts on.
func removes(_ context.Context, o client.Object) []reconcile.Request {
	if name := o.GetLabels()[LabelMachine]; name != "" {
		return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: o.GetNamespace(), Name: name}}}
	}
	return nil
}

// Reconcile removes a deleted Machine's node, and forgets its read once it is gone; otherwise it sets the Machine's cluster label, acts
// on its disrupt request and reads its node, holding the Machine of an installed node with the
// remove finalizer. A Machine
// of a released Cluster loses the remove finalizer and its node is not read.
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
		// A changed label runs the reconciler again.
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

// replaceIgnored answers a replace request on a Machine no Provision made, which the controller
// cannot replace: the condition Replacement=False/NotProvisioned and one ReplaceIgnored event. The
// condition goes with the request. A Provision's Machine is left to the Provision reconciler.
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

// remove removes the node of a deleted Machine before the Machine goes: it waits while its pool
// lists the Machine inline, unless the pool is being deleted too, then creates the Operation
// <machine>-remove, which runs the remove phase of the Machine's cluster and retires its name, and
// drops the finalizer once it succeeded. For a node the controller never read as installed, as one
// deleted while it reboots into its install, the Operation retires the name without the remove
// phase: the node never ran in the cluster, and its actions would find no part of it there. A
// Machine whose Cluster is gone goes at once: no store is left to retire its name in. A failed Operation the operator deletes is created again, which is
// how the operator tries again.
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
		// A pool deleted in the foreground keeps its machines until its Machines are gone.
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
		// An earlier Machine of the name left it, as one of another Cluster: it removed no node
		// of this Machine, so it goes, and the next reconcile creates this one's.
		r.Recorder.Eventf(m, &op, corev1.EventTypeNormal, "StaleRemoveDeleted", "Remove", "deleted Operation %s of an earlier Machine %s", name, m.Name)
		return ctrl.Result{RequeueAfter: r.Timing.Retry}, client.IgnoreNotFound(r.Client.Delete(ctx, &op, client.Preconditions{UID: &op.UID}))
	case err == nil && !ownRemoval(&op, m):
		// Another Operation holds the name: an earlier Machine's that runs or waits, or one that
		// is no removal the controller made of the name. The controller deletes none of them.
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

// removalOf reports whether op is a removal the controller made for a Machine of m's name: a
// remove, or a retire, of that name.
func removalOf(op *v1.Operation, m *v1.Machine) bool {
	return op.Labels[ops.LabelCreatedBy] == ops.CreatedBy &&
		(op.Spec.Remove != nil && op.Spec.Remove.Name == m.Name ||
			op.Spec.Revoke != nil && op.Spec.Revoke.Retire && op.Spec.Revoke.Name == m.Name)
}

// ownRemoval reports whether op is m's own removal: one that carries m's UID and names m's
// Cluster.
func ownRemoval(op *v1.Operation, m *v1.Machine) bool {
	return removalOf(op, m) && op.Labels[LabelMachineUID] == string(m.UID) && op.Spec.ClusterRef.Name == m.Spec.ClusterRef.Name
}

// earlierRemoval reports whether op is the ended removal of an earlier Machine of m's name: one
// that carries another Machine's UID and succeeded or failed.
func earlierRemoval(op *v1.Operation, m *v1.Machine) bool {
	uid, labelled := op.Labels[LabelMachineUID]
	ended := op.Status.Phase == v1.OperationSucceeded || op.Status.Phase == v1.OperationFailed
	return labelled && uid != string(m.UID) && removalOf(op, m) && ended
}

// clusterOf is the Cluster the Machine's clusterRef names, nil when it does not exist.
func (r *MachineReconciler) clusterOf(ctx context.Context, m *v1.Machine) (*v1.Cluster, error) {
	var c v1.Cluster
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: m.Spec.ClusterRef.Name}, &c); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return &c, nil
}

// letGo drops the remove finalizer of a deleted Machine of a released Cluster, so it goes without
// the remove phase and its name is not retired. The Machine's remove Operation that waits, as one
// created while the cluster was paused, is deleted with it; one that runs ends first. Another
// Operation of the name that has not ended stays, and the Machine waits for it to end or go.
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
		// The Operation's change runs the reconciler again.
		return ctrl.Result{}, nil
	default:
		if err := r.Client.Delete(ctx, &op, client.Preconditions{UID: &op.UID}); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
	}
	controllerutil.RemoveFinalizer(m, FinalizerRemove)
	return ctrl.Result{}, r.Client.Update(ctx, m)
}

// label sets the Machine's cluster label to its clusterRef and reports whether it changed it.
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

// observe reads the Machine's node into its status.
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
	// unreached writes a node the controller did not reach, or that answered as another node: the
	// phase Unreachable, and the rest of the status as it last read it.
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
		// The controller let go of the cluster: it reads no node of it, and a deleted Machine
		// removes no node.
		if controllerutil.RemoveFinalizer(m, FinalizerRemove) {
			return ctrl.Result{}, r.Client.Update(ctx, m)
		}
		return ctrl.Result{}, nil
	}
	store, err := secretsourcekube.LoadStore(ctx, r.SecretReader, &c)
	if err != nil {
		return again, notReady(ReasonNoSecrets, err.Error())
	}
	// The admin certificate serves this reconcile alone and stays in memory.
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
		// Before the write, so the Cluster reconcile the write starts finds the read.
		r.Observations.set(m, read, o.Running, o.RootHash, o.Materials)
		// The node holds a certificate of its name: the finalizer goes on before the status says
		// Installed, so a Machine deleted at any time after waits for its name to be retired.
		// The install put it on already when the controller installed the node. A finalizer changes
		// neither the generation nor the labels, so the update does not run the reconciler again.
		if controllerutil.AddFinalizer(m, FinalizerRemove) {
			if err := r.Client.Update(ctx, m); err != nil {
				return ctrl.Result{}, err
			}
		}
		return ctrl.Result{RequeueAfter: r.Timing.Observe}, r.observed(ctx, m, o, store.Secrets.TrustGeneration, c.Status.Run)
	case errors.Is(err, sdk.ErrOtherNode):
		return ctrl.Result{RequeueAfter: r.Timing.Observe}, unreached(ReasonOtherNode, err.Error())
	}
	unknown, isUnknown := node.UnknownCertificate(err)
	switch {
	case !errors.Is(err, sdk.ErrNotInstalled) && !isUnknown:
		return ctrl.Result{RequeueAfter: r.backoff(m, v1.ConditionReady, ReasonUnreachable)}, unreached(ReasonUnreachable, err.Error())
	case isUnknown && ranInstalled(m) && m.Spec.Fingerprint == "":
		// Another server at the address of an installed node would get the node's credentials.
		msg := unknownIdentity(m.Spec.Address, unknown)
		if c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionReady); c == nil || c.Reason != ReasonUnknownIdentity {
			r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, ReasonUnknownIdentity, "Observe", "%s", msg)
		}
		return ctrl.Result{RequeueAfter: r.Timing.Observe}, unreached(ReasonUnknownIdentity, msg)
	}
	// The node said over an unverified connection that it runs in maintenance mode, which anyone
	// at the address can say, or presented a certificate the cluster CAs did not issue: a node in
	// maintenance mode whose image carries a Bootstrap CA refuses even that unverified call to the
	// admin certificate. node.Install tells it from another server: it pins the node's
	// fingerprint with sdk.DialMaintenance and records it before it sends anything; a preset
	// spec.fingerprint pins it before the first call.
	return r.maintenance(ctx, m, &c, store, cert)
}

// ranInstalled reports whether the controller ever read m's node as an installed node of its
// cluster: only that read records the image it runs and its node certificate's expiry. The
// fingerprint in status.os is the one an install pinned, which a node that has not been
// installed yet also has.
func ranInstalled(m *v1.Machine) bool {
	return m.Status.OS != nil && (m.Status.OS.RootHash != "" || m.Status.OS.CertificateNotAfter != nil)
}

// unknownIdentity says that the server at addr presents cert, which the cluster CAs did not
// issue, at the address of a machine that ran as an installed node.
func unknownIdentity(addr string, cert *x509.Certificate) string {
	what := "a certificate"
	if cert != nil {
		what = fmt.Sprintf("a certificate of fingerprint %s issued by %s", pki.Fingerprint(cert.Raw), cmp.Or(cert.Issuer.CommonName, cert.Issuer.String()))
	}
	return fmt.Sprintf("the server at %s, the address of an installed node, presents %s, which the cluster CAs did not issue; "+
		"the controller sends it no install, since another server would get the node's credentials. "+
		"If the node was wiped and waits in maintenance mode, set spec.fingerprint to the fingerprint its console shows", addr, what)
}

// maintenance installs the node that waits in maintenance mode, unless its cluster is paused.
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
	// A node is installed with the image its pool's pin names, or the tag's while none.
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
		// The install gives the node a certificate of its name, so a Machine deleted from now on
		// waits for its name to be retired, also when the install fails on its way: the node may
		// have got it. A Machine whose install stopped before has no finalizer and goes at once.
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

// failed writes the install of m that failed with err, with an event when its reason is new, and
// says when to try again: after Timing.Observe for a permanent *node.Error, with backoff for
// another. Any other error is the API server's.
func (r *MachineReconciler) failed(ctx context.Context, m *v1.Machine, err error) (ctrl.Result, error) {
	var e *node.Error
	switch {
	case errors.As(err, &e):
		// One event per failure, not one per attempt: m holds the condition its last attempt wrote.
		if c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionInstalled); c == nil || c.Reason != e.Reason {
			r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, "InstallFailed", "Install", "%s: %s", e.Reason, e.Message)
		}
		if e.Permanent {
			return ctrl.Result{RequeueAfter: r.Timing.Observe}, r.installFailed(ctx, m, e)
		}
		return ctrl.Result{RequeueAfter: r.backoff(m, v1.ConditionInstalled, e.Reason)}, r.installFailed(ctx, m, e)
	default:
		// An error of the API server, as from writing the pinned fingerprint.
		return ctrl.Result{}, err
	}
}

// holdForRemoval puts the remove finalizer on the Machine m as the API server holds it now, read
// past the cache, before m's install is sent. It writes to m alone: a Machine of the name that
// replaced m, or m being deleted, stops the install with an error. The write's resourceVersion
// keeps a replacement between read and write out too; after a conflict it reads m again.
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

// pinned writes the fingerprint the install of m is pinned to, before the node gets anything,
// and says how it was trusted: by spec.fingerprint, on first use, or anew after the node made a
// new certificate.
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

// installFailed writes an install that did not happen: Failed when it stands until something
// changes, Unreachable for a node it did not reach, the phase it has for a node that answered in
// normal mode, which the next read observes, and Maintenance for the others.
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

// backoff is how soon to try the node of m again after a failure that its condition typ gives
// with reason: Timing.Retry after the first such failure, then as long as the condition has
// held, so the wait doubles with each failure, up to Timing.Observe. A dead node, or an install
// the node keeps refusing, thus holds a worker ever more rarely.
func (r *MachineReconciler) backoff(m *v1.Machine, typ, reason string) time.Duration {
	c := meta.FindStatusCondition(m.Status.Conditions, typ)
	if c == nil || c.Reason != reason {
		return r.Timing.Retry
	}
	return min(max(time.Since(c.LastTransitionTime.Time), r.Timing.Retry), max(r.Timing.Observe, r.Timing.Retry))
}

// observed writes what the installed node reported. store is the secrets store's trust
// generation: a node that holds a newer one was reached with an older copy of the store. run is
// the cluster's last run, which keeps the node Updating while it changes it.
func (r *MachineReconciler) observed(ctx context.Context, machine *v1.Machine, o node.Observation, store uint64, run *v1.ClusterRun) error {
	installed := false
	err := r.setStatus(ctx, client.ObjectKeyFromObject(machine), func(m *v1.Machine) {
		// A node the controller installed: the phase may have turned Unreachable while it
		// rebooted, so its Installed condition tells.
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

// setStatus changes the Machine's status as setMachineStatus does.
func (r *MachineReconciler) setStatus(ctx context.Context, key client.ObjectKey, change func(*v1.Machine)) error {
	return setMachineStatus(ctx, r.Client, key, change)
}

// setMachineStatus reads the Machine again, changes its status with change, compares its running
// config with its desired one when the desired one is known, and writes the status unless it
// stays the same, again after a conflict. The Cluster and the Machine reconcilers both write a
// Machine's status, so a conflict between them is ordinary.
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

// condition sets a condition of the Machine at its generation.
func condition(m *v1.Machine, typ string, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: typ, Status: status, Reason: reason, Message: msg, ObservedGeneration: m.Generation})
}

// timeOrNil is t to the second for a Machine's status, nil when t is zero.
func timeOrNil(t time.Time) *metav1.Time {
	if t.IsZero() {
		return nil
	}
	mt := metav1.NewTime(t).Rfc3339Copy()
	return &mt
}
