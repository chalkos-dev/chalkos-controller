package controllers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
	"github.com/chalkos-dev/chalkos/pkg/sdk/operation"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
	"github.com/chalkos-dev/chalkos-controller/pkg/runrecord"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=operations,verbs=get;list;watch;delete
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=operations/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update

// OutputSecretType is the type of the Secrets an Operation writes its outputs to.
const OutputSecretType corev1.SecretType = "fleet.chalkos.dev/operation-output"

// currentMessage is the message of a Stale condition that is False.
const currentMessage = "the outputs were made from the materials as the cluster holds them now"

// OpRunner executes the Operations' jobs the OperationReconciler starts: it takes the cluster's
// Lease and keeps it while the job runs, builds the job's environment as the Runner does, runs it
// with ops.Execute, and writes the outcome into the Operation's status, its trail into the log,
// and its start and end into Events.
type OpRunner struct {
	Client client.Client
	// Reader reads past the cache: the manager's API reader.
	Reader   client.Reader
	Recorder events.EventRecorder
	// Executor names the controller, as controller/<pod>; a job's executor adds /<operation>.
	Executor string
	// LeaseDuration is how long the Lease holds after a renewal; Poll the time between two looks
	// at nodes a rotation waits for; Timeout how long it waits for one node.
	LeaseDuration, Poll, Timeout time.Duration
	// Overdue is how long a disruption may stay approved before the controller warns.
	Overdue time.Duration
}

// Execute runs the job of the Operation key. A Lease another executor holds fails with an
// *enginekube.HeldError before anything changes; every other outcome goes into the Operation's
// status.
func (x *OpRunner) Execute(ctx context.Context, key client.ObjectKey, job ops.Job) error {
	log := ctrl.LoggerFrom(ctx).WithValues("operation", key.String())
	none := func(s string) string { return s }
	var op v1.Operation
	if err := x.Reader.Get(ctx, key, &op); err != nil {
		return client.IgnoreNotFound(err)
	}
	if string(op.UID) != job.UID {
		// The Operation the job was started for is gone, and another of the name took its place.
		return nil
	}
	var c v1.Cluster
	if err := x.Reader.Get(ctx, client.ObjectKey{Namespace: key.Namespace, Name: op.Spec.ClusterRef.Name}, &c); err != nil {
		return x.ended(ctx, &op, ops.Outcome{}, err, none)
	}
	executor := x.Executor + "/" + op.Name
	lease := &enginekube.Lease{Client: x.Client, Key: client.ObjectKey{Namespace: key.Namespace, Name: enginekube.LeaseName(c.Name)},
		Holder: executor, Duration: x.LeaseDuration}
	var held *enginekube.HeldError
	if err := lease.Acquire(ctx); errors.As(err, &held) {
		return err
	} else if err != nil {
		return x.ended(ctx, &op, ops.Outcome{}, err, none)
	}
	ctx, free := keepLease(ctx, lease, log)
	defer free()
	ce, err := loadCluster(ctx, x.Client, x.Reader, &c)
	if err != nil {
		free()
		return x.ended(ctx, &op, ops.Outcome{}, err, ce.redact)
	}
	env := x.env(ctx, &op, &c, ce, executor, lease, log)
	if job.Refresh {
		return x.refresh(ctx, &op, env, job, free, ce.redact)
	}
	if err := setOperationStatus(ctx, x.Client, &op, func(o *v1.Operation) {
		o.Status.Phase, o.Status.Executor = v1.OperationRunning, executor
		if o.Status.Started == nil {
			now := metav1.Now()
			o.Status.Started = &now
		}
		setCondition(o, ops.ReasonRunning, ops.Describe(o.Spec)+" runs under the cluster's Lease")
	}); err != nil {
		return client.IgnoreNotFound(err)
	}
	x.Recorder.Eventf(&op, nil, corev1.EventTypeNormal, "OperationStarted", "Operation", "%s: took the cluster's Lease", ops.Describe(op.Spec))
	out, err := ops.Execute(ctx, env, job)
	if x.publish(ctx, &op, out, err, nil, ce.redact, log) {
		free()
	}
	return x.ended(ctx, &op, out, err, ce.redact)
}

// env is the job's environment on the cluster c.
func (x *OpRunner) env(ctx context.Context, op *v1.Operation, c *v1.Cluster, ce *clusterEnv, executor string, lease *enginekube.Lease, log logr.Logger) *ops.Env {
	secrets := ce.store.Secrets
	key := client.ObjectKeyFromObject(op)
	// The token goes into the cluster's run record, whose target stays the one its last run was
	// planned from.
	target := ""
	if c.Status.Run != nil {
		target = c.Status.Run.Target
	}
	store := &enginekube.RunStore{Client: x.Client, Reader: runrecord.Reader{Reader: x.Reader}, Key: client.ObjectKeyFromObject(c), Target: target, Redact: ce.redact}
	var disruption ops.Disruption
	if op.Spec.Disrupt != nil {
		disruption = &machineDisruption{client: x.Client, reader: x.Reader, recorder: x.Recorder, op: key, opUID: op.UID,
			machine: client.ObjectKey{Namespace: op.Namespace, Name: op.Spec.Disrupt.Name},
			store: &ops.DisruptionStore{Op: operationDisruption{client: x.Client, reader: x.Reader, key: key, uid: op.UID}, Cluster: store,
				OnTrail: func(e engine.TrailEntry) {
					line := ce.redact(e.Line)
					if err := setOperationStatus(ctx, x.Client, op, func(o *v1.Operation) { o.Status.Last = line }); err != nil {
						log.Error(err, "write the Operation's last line")
					}
				}}}
	}
	return &ops.Env{
		Cluster: ce.dc, Nodes: ce.nodes, Dial: ce.dial, Call: ce.call, Lease: lease, Store: store,
		Secrets: &secrets, SecretsName: ce.store.Name(), Executor: executor, Poll: x.Poll, Timeout: x.Timeout,
		Disruption: disruption, Overdue: x.Overdue,
		Update: func(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error) {
			return updateStore(context.WithoutCancel(ctx), x.Client, x.Reader, c, change)
		},
		Rotations: &rotationStore{client: x.Client, reader: x.Reader, cluster: c},
		Outputs:   operationOutputs{reader: x.Reader, namespace: c.Namespace, cluster: c.Name},
		WriteSecret: func(ctx context.Context, name, k string, data []byte) error {
			return x.writeSecret(ctx, op, name, k, data)
		},
		Progress: func(out ops.Outcome) error {
			return setOperationStatus(ctx, x.Client, op, func(o *v1.Operation) { outcomeInto(o, out, ce.redact) })
		},
		Say:  func(format string, args ...any) { log.Info(ce.redact(fmt.Sprintf(format, args...))) },
		Warn: func(format string, args ...any) { log.Info(ce.redact(fmt.Sprintf(format, args...)), "warning", true) },
	}
}

// ended writes where the job left the Operation: Succeeded or Paused from its outcome; Failed for
// a refusal; Paused to be tried again after any other error. It records as Events the guards of a
// rotation that hold its finish now and those that held it when the job started, op's, and passed.
func (x *OpRunner) ended(ctx context.Context, op *v1.Operation, out ops.Outcome, err error, redact func(string) string) error {
	ctx = context.WithoutCancel(ctx)
	now := metav1.Now()
	phase, reason, msg := out.Phase, out.Reason, redact(out.Message)
	eventType, eventReason := corev1.EventTypeNormal, "Operation"+string(out.Phase)
	if _, refused := errors.AsType[*ops.Refused](err); refused {
		phase, reason, msg, eventType, eventReason = v1.OperationFailed, ops.ReasonFailed, redact(err.Error()), corev1.EventTypeWarning, "OperationFailed"
	} else if err != nil {
		phase, reason, msg, eventType, eventReason = v1.OperationPaused, ops.ReasonRetryWait, redact(err.Error()), corev1.EventTypeWarning, "OperationRetrying"
	}
	var waiting, overdue, passed []string
	serr := setOperationStatus(ctx, x.Client, op, func(o *v1.Operation) {
		outcomeInto(o, out, redact)
		waiting, overdue, passed = guardChanges(op.Status.Rotation, o.Status.Rotation)
		o.Status.Phase, o.Status.Retry = phase, nil
		if reason == ops.ReasonRetryWait {
			o.Status.Retry = &v1.OperationRetry{At: now, Error: msg}
		}
		if phase == v1.OperationSucceeded || phase == v1.OperationFailed {
			o.Status.Finished = &now
		}
		setCondition(o, reason, msg)
	})
	if apierrors.IsNotFound(serr) {
		return nil
	}
	x.Recorder.Eventf(op, nil, eventType, eventReason, "Operation", "%s: %s", ops.Describe(op.Spec), msg)
	if len(waiting) > 0 {
		x.Recorder.Eventf(op, nil, corev1.EventTypeNormal, "GuardWaiting", "Operation", "the finish waits for %s", strs.And(waiting))
	}
	for _, name := range overdue {
		x.Recorder.Eventf(op, nil, corev1.EventTypeWarning, "GuardOverdue", "Operation", "%s has held longer than its flavor expects", name)
	}
	if len(passed) > 0 {
		x.Recorder.Eventf(op, nil, corev1.EventTypeNormal, "GuardPassed", "Operation", "%s passed", strs.And(passed))
	}
	return serr
}

// publish writes what the job's outcome records while the job still holds the Lease: into the
// Operation's status, its material versions among them, so a rotation that takes the Lease next
// finds the outputs the job issued; and, for a disrupt Operation that succeeded, into its Machine,
// so a disrupt Operation that takes the Lease next approves after the end of this one. A refresh
// that succeeded passes refreshed, its refresh time, which the same write records with the retry
// record cleared, so the new versions never stand beside the old refresh time. The end follows
// once the Lease is free. It reports whether the writes went through; if not, the job keeps the
// Lease until the end is written, and the Machine reconciler ends the Machine's condition after it.
func (x *OpRunner) publish(ctx context.Context, op *v1.Operation, out ops.Outcome, jobErr error, refreshed *metav1.Time, redact func(string) string, log logr.Logger) bool {
	ctx = context.WithoutCancel(ctx)
	err := setOperationStatus(ctx, x.Client, op, func(o *v1.Operation) {
		outcomeInto(o, out, redact)
		if refreshed != nil {
			o.Status.Retry, o.Status.Refreshed = nil, refreshed
		}
	})
	if err == nil && op.Spec.Disrupt != nil && jobErr == nil && out.Phase == v1.OperationSucceeded {
		err = disruptionEnded(ctx, x.Client, x.Reader, x.Recorder, op, out)
	}
	if client.IgnoreNotFound(err) != nil {
		log.Error(err, "record the Operation's outcome")
	}
	return err == nil
}

// refresh runs a succeeded run Operation's operation again for its stale outputs. Stale is
// Refreshing while it runs. On success the status takes the new versions, expiry and refresh time,
// and Stale turns Current; a failure leaves Stale RefreshFailed with a retry record, and an
// operation the cluster's images can no longer run NotRefreshable. The phase stays Succeeded.
func (x *OpRunner) refresh(ctx context.Context, op *v1.Operation, env *ops.Env, job ops.Job, free func(), redact func(string) string) error {
	if err := setOperationStatus(ctx, x.Client, op, func(o *v1.Operation) {
		setStale(o, metav1.ConditionTrue, ops.ReasonRefreshing, "the controller runs "+o.Spec.Run.Operation+" again under the cluster's Lease")
	}); err != nil {
		return client.IgnoreNotFound(err)
	}
	out, err := ops.Execute(ctx, env, job)
	now := metav1.Now()
	if err != nil || x.publish(ctx, op, out, nil, &now, redact, ctrl.LoggerFrom(ctx)) {
		free()
	}
	ctx = context.WithoutCancel(ctx)
	_, notRefreshable := errors.AsType[*ops.NotRefreshable](err)
	serr := setOperationStatus(ctx, x.Client, op, func(o *v1.Operation) {
		switch {
		case notRefreshable:
			setStale(o, metav1.ConditionTrue, ops.ReasonNotRefreshable, redact(err.Error()))
		case err != nil:
			o.Status.Retry = &v1.OperationRetry{At: now, Error: redact(err.Error())}
			setStale(o, metav1.ConditionTrue, ops.ReasonRefreshFailed, redact(err.Error())+"; the controller tries again after --run-retry")
		default:
			outcomeInto(o, out, redact)
			o.Status.Retry, o.Status.Refreshed = nil, &now
			setStale(o, metav1.ConditionFalse, ops.ReasonCurrent, currentMessage)
		}
	})
	if apierrors.IsNotFound(serr) {
		// Deleted while it ran: a Secret written meanwhile carries the owner reference and goes.
		return nil
	}
	switch {
	case notRefreshable:
		x.Recorder.Eventf(op, nil, corev1.EventTypeWarning, "RefreshFailed", "Operation", "%s; the controller does not try again", redact(err.Error()))
	case err != nil:
		x.Recorder.Eventf(op, nil, corev1.EventTypeWarning, "RefreshFailed", "Operation", "%s; the controller tries again", redact(err.Error()))
	default:
		x.Recorder.Eventf(op, nil, corev1.EventTypeNormal, "OutputsRefreshed", "Operation", "%s; %s", redact(out.Message), issuedBy(out.Materials))
	}
	return serr
}

// outcomeInto writes the outcome's fields into o's status, redacted. Material versions make the
// Stale condition Current.
func outcomeInto(o *v1.Operation, out ops.Outcome, redact func(string) string) {
	if out.Fence != "" {
		o.Status.Fence = out.Fence
	}
	if out.Last != "" {
		o.Status.Last = redact(out.Last)
	}
	if r := out.Rotation; r != nil {
		r = r.DeepCopy()
		for i := range r.Waiting {
			r.Waiting[i] = redact(r.Waiting[i])
		}
		for i := range r.Guards {
			r.Guards[i].Reason = redact(r.Guards[i].Reason)
		}
		r.Finished = redact(r.Finished)
		o.Status.Rotation = r
	}
	if out.Revocation != nil {
		o.Status.Revocation = out.Revocation
	}
	if out.Renewed != nil {
		o.Status.Renewed = out.Renewed
	}
	if out.Outputs != nil {
		o.Status.Outputs = out.Outputs
	}
	if out.Materials != nil {
		o.Status.Materials, o.Status.Expires = out.Materials, out.Expires
		setStale(o, metav1.ConditionFalse, ops.ReasonCurrent, currentMessage)
	}
}

// setCondition sets o's Progressing condition at its generation: True while it is Pending or
// Running.
func setCondition(o *v1.Operation, reason, msg string) {
	status := metav1.ConditionFalse
	if o.Status.Phase == v1.OperationRunning || o.Status.Phase == v1.OperationPending {
		status = metav1.ConditionTrue
	}
	meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{Type: v1.ConditionProgressing, Status: status,
		Reason: reason, Message: msg, ObservedGeneration: o.Generation})
	o.Status.ObservedGeneration = o.Generation
	o.Status.Operation = ops.Describe(o.Spec)
}

// setStale sets o's Stale condition; it reports whether its status or reason changed.
func setStale(o *v1.Operation, status metav1.ConditionStatus, reason, msg string) bool {
	before := meta.FindStatusCondition(o.Status.Conditions, v1.ConditionStale)
	changed := before == nil || before.Status != status || before.Reason != reason
	meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{Type: v1.ConditionStale, Status: status,
		Reason: reason, Message: msg, ObservedGeneration: o.Generation})
	return changed
}

// setOperationStatus changes the status of the Operation op, again after a conflict. It writes
// to op alone: an Operation of the name that replaced op since counts as op gone, NotFound, so a
// job of a deleted Operation never writes into its successor. The write's resourceVersion keeps a
// replacement between read and write out too.
func setOperationStatus(ctx context.Context, c client.Client, op *v1.Operation, change func(*v1.Operation)) error {
	key := client.ObjectKeyFromObject(op)
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var o v1.Operation
		if err := c.Get(ctx, key, &o); err != nil {
			return err
		}
		if o.UID != op.UID {
			return apierrors.NewNotFound(v1.GroupVersion.WithResource("operations").GroupResource(), key.Name)
		}
		before := o.DeepCopy()
		change(&o)
		return patchStatus(ctx, c, &o, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}), before.Status, o.Status)
	})
}

// writeSecret writes data under k into the Secret name of op's namespace, which op owns: it
// creates it, or updates one op owns already. A Secret of the name that op does not own is left
// alone.
func (x *OpRunner) writeSecret(ctx context.Context, op *v1.Operation, name, k string, data []byte) error {
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: op.Namespace, Name: name}}
	err := x.Reader.Get(ctx, client.ObjectKeyFromObject(sec), sec)
	switch {
	case apierrors.IsNotFound(err):
		sec.Type, sec.Data = OutputSecretType, map[string][]byte{k: data}
		if err := controllerutil.SetControllerReference(op, sec, x.Client.Scheme()); err != nil {
			return err
		}
		return x.Client.Create(ctx, sec)
	case err != nil:
		return err
	case !metav1.IsControlledBy(sec, op):
		return fmt.Errorf("the Secret %s exists and Operation %s does not own it; name another Secret for the output %s", name, op.Name, k)
	}
	if sec.Data == nil {
		sec.Data = map[string][]byte{}
	}
	sec.Data[k] = data
	return x.Client.Update(ctx, sec)
}

// operationOutputs are the run Operations of one cluster that record material versions, as the
// rotation driver's Outputs: the finish waits while one of them is stale. It reads past the cache,
// so a refresh that just ended counts.
type operationOutputs struct {
	reader             client.Reader
	namespace, cluster string
}

func (o operationOutputs) Derived(ctx context.Context, materials []string) ([]rotation.TrackedOutput, error) {
	var list v1.OperationList
	if err := o.reader.List(ctx, &list, client.InNamespace(o.namespace)); err != nil {
		return nil, err
	}
	var out []rotation.TrackedOutput
	for i := range list.Items {
		op := &list.Items[i]
		if op.Spec.ClusterRef.Name != o.cluster || op.DeletionTimestamp != nil {
			continue
		}
		t, ok := ops.Tracked(o.namespace, ops.OpOf(op))
		if ok && slices.ContainsFunc(t.Materials, func(v operation.MaterialVersion) bool { return slices.Contains(materials, v.Name) }) {
			out = append(out, t)
		}
	}
	return out, nil
}

// issuedBy says which value each material issues from, as "ca issued by sha256:c07a9f1342be".
func issuedBy(vs []v1.MaterialVersion) string {
	parts := make([]string, 0, len(vs))
	for _, v := range vs {
		parts = append(parts, v.Name+" issued by "+v.Issuer)
	}
	return strings.Join(parts, ", ")
}

// guardChanges are the guards of after that before did not list, those after marks overdue that
// before did not, and those before listed that after does not.
func guardChanges(before, after *v1.OperationRotation) (waiting, overdue, passed []string) {
	of := func(r *v1.OperationRotation) map[string]v1.RotationGuard {
		m := map[string]v1.RotationGuard{}
		if r != nil {
			for _, g := range r.Guards {
				m[g.Name] = g
			}
		}
		return m
	}
	b, a := of(before), of(after)
	for _, name := range slices.Sorted(maps.Keys(a)) {
		g, had := b[name]
		if !had {
			waiting = append(waiting, name)
		}
		if a[name].Overdue && !g.Overdue {
			overdue = append(overdue, name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(b)) {
		if _, still := a[name]; !still {
			passed = append(passed, name)
		}
	}
	return waiting, overdue, passed
}

// OperationReconciler decides about each Operation with ops.Decide and starts its job in the
// operation manager, writing the phase and the Progressing condition that say why it stands where
// it does. A run Operation that recorded material versions gets a Stale condition that follows
// the cluster's store, and is run again once its outputs went stale. It deletes the controller's
// own Operations History after they finished. It reconciles an Operation when it or another
// Operation of its cluster changes, when its Cluster changes, as when a run ends and frees the
// Lease or the store changes the cluster's trust, and when its job ends.
type OperationReconciler struct {
	Client client.Client
	// SecretReader reads the cluster's store past the cache: the manager's API reader.
	SecretReader client.Reader
	Recorder     events.EventRecorder
	Ops          *runs.Manager[ops.Job]
	// RetryAfter is how long a failed attempt waits; LeaseRetry how soon an Operation whose Lease
	// another executor held is tried again; Retry how soon a store that could not be read is read
	// again; History how long the controller keeps its own Operations once they finished.
	RetryAfter, LeaseRetry, Retry, History time.Duration

	ended chan event.GenericEvent
}

// SetupWithManager registers the reconciler.
func (r *OperationReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.ended = make(chan event.GenericEvent, 64)
	return ctrl.NewControllerManagedBy(mgr).Named("operation").
		For(&v1.Operation{}).
		Watches(&v1.Operation{}, handler.EnqueueRequestsFromMapFunc(r.ofCluster)).
		Watches(&v1.Cluster{}, handler.EnqueueRequestsFromMapFunc(r.ofCluster)).
		WatchesRawSource(source.Channel(r.ended, &handler.EnqueueRequestForObject{})).
		Complete(r)
}

// ofCluster maps an Operation or a Cluster to the Operations of the cluster.
func (r *OperationReconciler) ofCluster(ctx context.Context, o client.Object) []reconcile.Request {
	cluster := o.GetName()
	if op, ok := o.(*v1.Operation); ok {
		cluster = op.Spec.ClusterRef.Name
	}
	var l v1.OperationList
	if err := r.Client.List(ctx, &l, client.InNamespace(o.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list the Operations of a namespace")
		return nil
	}
	var out []reconcile.Request
	for _, op := range l.Items {
		if op.Spec.ClusterRef.Name == cluster {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&op)})
		}
	}
	return out
}

// JobEnded reconciles the Operation of a job that ended at once: the operation manager's Ended.
// A full queue drops it, and the next change of the Operation's cluster reconciles it.
func (r *OperationReconciler) JobEnded(key client.ObjectKey, _ ops.Job, _ error) {
	select {
	case r.ended <- event.GenericEvent{Object: &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}}:
	default:
	}
}

// Reconcile decides about the Operation and acts.
func (r *OperationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var op v1.Operation
	if err := r.Client.Get(ctx, req.NamespacedName, &op); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	now := time.Now()
	s := ops.State{Op: ops.OpOf(&op), Now: now, RetryAfter: r.RetryAfter}
	if gone, after := ops.Expired(s.Op, r.History, now); gone {
		return ctrl.Result{}, client.IgnoreNotFound(r.Client.Delete(ctx, &op, client.Preconditions{UID: &op.UID}))
	} else if s.Op.Ended() && (op.Spec.Run == nil || op.Status.Phase != v1.OperationSucceeded || len(op.Status.Materials) == 0) {
		// An ended run Operation that recorded versions is not done with: its Stale condition
		// follows the store, and it may want a refresh.
		return ctrl.Result{RequeueAfter: after}, nil
	}
	var c v1.Cluster
	switch err := r.Client.Get(ctx, client.ObjectKey{Namespace: op.Namespace, Name: op.Spec.ClusterRef.Name}, &c); {
	case apierrors.IsNotFound(err):
		return ctrl.Result{}, r.decided(ctx, &op, ops.Decision{Phase: v1.OperationPending, Reason: ops.ReasonClusterUnknown,
			Message: fmt.Sprintf("the namespace holds no Cluster %s", op.Spec.ClusterRef.Name)})
	case err != nil:
		return ctrl.Result{}, err
	}
	s.Paused = c.Spec.Paused
	var list v1.OperationList
	if err := r.Client.List(ctx, &list, client.InNamespace(op.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	for i := range list.Items {
		if o := &list.Items[i]; o.UID != op.UID && o.Spec.ClusterRef.Name == c.Name {
			s.Others = append(s.Others, ops.OpOf(o))
		}
	}
	_, s.Active = r.Ops.Active(req.NamespacedName)
	if s.Op.Ended() {
		if result, err := r.stale(ctx, &op, &c, &s); err != nil || result.RequeueAfter > 0 {
			return result, err
		}
	}
	if op.Spec.Rotate != nil && op.Status.Rotation != nil {
		s.OutputsCurrent = ops.OutputsCurrent(op.Status.Rotation.Guards, op.Namespace, s.Others)
	}
	if op.Spec.Rotate != nil && !s.Active {
		st, err := secretsourcekube.LoadStore(ctx, r.SecretReader, &c)
		if err != nil {
			return ctrl.Result{RequeueAfter: r.Retry}, r.decided(ctx, &op, ops.Decision{Phase: v1.OperationPending, Reason: ReasonNoSecrets, Message: err.Error()})
		}
		if rot := st.Secrets.Rotation; rot != nil {
			s.Recorded = &ops.Recorded{Target: st.Secrets.RotationTarget().String(), Phase: string(rot.Phase), Begun: rot.Begun}
		}
	}
	d := ops.Decide(s)
	var result ctrl.Result
	switch d.Action {
	case ops.Start:
		at, lastErr := r.Ops.Last(req.NamespacedName)
		var held *enginekube.HeldError
		if errors.As(lastErr, &held) && time.Since(at) < r.LeaseRetry {
			d.Reason, d.Message = ops.ReasonLeaseHeld, held.Error()+"; the controller tries again"
			result.RequeueAfter = r.LeaseRetry - time.Since(at)
			break
		}
		job := ops.Job{Name: op.Name, UID: string(op.UID), Spec: op.Spec, Status: op.Status, Begin: d.Begin}
		if !r.Ops.Run(req.NamespacedName, job) {
			result.RequeueAfter = startRetry
		}
	case ops.Refresh:
		at, lastErr := r.Ops.Last(req.NamespacedName)
		var held *enginekube.HeldError
		if errors.As(lastErr, &held) && time.Since(at) < r.LeaseRetry {
			d.StaleMessage = "the refresh waits: " + held.Error()
			result.RequeueAfter = r.LeaseRetry - time.Since(at)
			break
		}
		job := ops.Job{Name: op.Name, UID: string(op.UID), Spec: op.Spec, Status: op.Status, Refresh: true}
		if !r.Ops.Run(req.NamespacedName, job) {
			result.RequeueAfter = startRetry
			break
		}
		// The job writes Refreshing itself.
		d.Stale = ""
	case ops.Wait:
		result.RequeueAfter = d.After
	}
	if s.Active {
		// The job writes the status while it runs.
		return result, nil
	}
	return result, r.decided(ctx, &op, d)
}

// stale sets the Stale condition of an ended run Operation from the versions the cluster's store
// gives its materials now, and s.Op.Stale with it. A change of the store changes the Cluster's
// status.trust, whose watch brings the reconcile. A store it cannot read is read again after
// Retry.
func (r *OperationReconciler) stale(ctx context.Context, op *v1.Operation, c *v1.Cluster, s *ops.State) (ctrl.Result, error) {
	st, err := secretsourcekube.LoadStore(ctx, r.SecretReader, c)
	if err != nil {
		ctrl.LoggerFrom(ctx).Info("read the cluster's secrets store", "error", err.Error())
		return ctrl.Result{RequeueAfter: r.Retry}, nil
	}
	if s.Active {
		return ctrl.Result{}, nil
	}
	if s.Op.Stale == ops.ReasonRefreshing {
		// A refresh that no job runs any more, as after a restart, is queued again.
		s.Op.Stale = ops.ReasonMaterialsChanged
	}
	rot := ""
	if st.Secrets.Rotation != nil {
		rot = st.Secrets.RotationTarget().String()
	}
	status, reason, msg, _ := ops.StaleOf(s.Op, ops.VersionsNow(st.Secrets, op.Status.Materials), rot)
	var changed bool
	if err := setOperationStatus(ctx, r.Client, op, func(o *v1.Operation) { changed = setStale(o, status, reason, msg) }); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if changed && reason == ops.ReasonMaterialsChanged {
		r.Recorder.Eventf(op, nil, corev1.EventTypeNormal, "OutputsStale", "Operation", "%s; the controller runs %s again", msg, op.Spec.Run.Operation)
	}
	s.Op.Stale = ""
	if status == metav1.ConditionTrue {
		s.Op.Stale = reason
	}
	return ctrl.Result{}, nil
}

// decided writes the decision's Stale condition, then, for an Operation that has not ended, its
// phase and Progressing condition; an End also ends the Operation.
func (r *OperationReconciler) decided(ctx context.Context, op *v1.Operation, d ops.Decision) error {
	return client.IgnoreNotFound(setOperationStatus(ctx, r.Client, op, func(o *v1.Operation) {
		if d.Stale != "" {
			setStale(o, metav1.ConditionTrue, d.Stale, d.StaleMessage)
		}
		if ops.OpOf(o).Ended() || d.Phase == "" {
			return
		}
		// A job that started meanwhile writes Running itself.
		if o.Status.Phase == v1.OperationRunning && d.Action == ops.Start {
			return
		}
		o.Status.Phase = d.Phase
		if d.Action == ops.End {
			now := metav1.Now()
			o.Status.Finished = &now
		}
		setCondition(o, d.Reason, d.Message)
	}))
}
