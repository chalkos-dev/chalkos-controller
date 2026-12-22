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

// OutputSecretType is the type of the Secrets that Operations write their outputs to.
const OutputSecretType corev1.SecretType = "fleet.chalkos.dev/operation-output"

// currentMessage is the message of the Stale condition when it is False.
const currentMessage = "the outputs were made from the materials as the cluster holds them now"

// OpRunner runs the jobs that the OperationReconciler starts. It holds the cluster's Lease while a
// job runs, builds the job's environment and runs it with ops.Execute. The outcome goes to the
// Operation's status, the trail to the log, and the start and end are recorded as Events.
type OpRunner struct {
	Client client.Client
	// Reader is the manager's API reader, which bypasses the cache.
	Reader   client.Reader
	Recorder events.EventRecorder
	// Executor is the controller's name, controller/<pod>. Jobs append /<operation> to it.
	Executor string
	// LeaseDuration is how long the Lease is valid after each renewal. Poll is how often to check
	// nodes that a rotation waits for, and Timeout is how long to wait for one node.
	LeaseDuration, Poll, Timeout time.Duration
	// Overdue is how long a disruption may stay approved before the controller warns.
	Overdue time.Duration
}

// Execute runs the job of the Operation key. If another executor holds the Lease, it returns an
// *enginekube.HeldError and changes nothing. Every other outcome is written to the Operation's
// status.
func (x *OpRunner) Execute(ctx context.Context, key client.ObjectKey, job ops.Job) error {
	log := ctrl.LoggerFrom(ctx).WithValues("operation", key.String())
	none := func(s string) string { return s }
	var op v1.Operation
	if err := x.Reader.Get(ctx, key, &op); err != nil {
		return client.IgnoreNotFound(err)
	}
	if string(op.UID) != job.UID {
		// The Operation of this job was deleted, and another one has taken its name.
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

// env returns the job's environment for the cluster c.
func (x *OpRunner) env(ctx context.Context, op *v1.Operation, c *v1.Cluster, ce *clusterEnv, executor string, lease *enginekube.Lease, log logr.Logger) *ops.Env {
	secrets := ce.store.Secrets
	key := client.ObjectKeyFromObject(op)
	// Taking a token writes the cluster's run record. Keep the target of the last run in it.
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

// ended writes the end of the job to the Operation's status. Without an error, the phase comes from
// the outcome. After an *ops.Refused it is Failed, and after any other error it is Paused until the
// retry.
//
// For a rotation, it also records Events for finish guards that are new, overdue or have passed
// since the job started. op is the Operation from the start of the job.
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

// publish writes the job's outcome while the job still holds the Lease, so that whoever takes the
// Lease next sees it:
//
//   - The outcome goes to the Operation's status, including its material versions. The next rotation
//     then knows about the outputs of this job.
//   - When a disrupt Operation succeeds, its Machine is updated too. The next disrupt Operation's
//     approval then comes after the end of this one.
//   - A successful refresh passes its time as refreshed. The same write clears the retry record, so
//     that new versions never appear with the old refresh time.
//
// The end of the Operation is written after the Lease has been released. publish reports whether
// its writes succeeded. If not, the job keeps the Lease until the end is written, and the Machine
// reconciler later ends the Machine's condition.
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

// refresh runs a succeeded run Operation again because its outputs are stale. The phase stays
// Succeeded; the condition Stale tells the progress: Refreshing while it runs, then Current with
// the new versions, expiry and refresh time. After a failure it is RefreshFailed with a time to
// retry, or NotRefreshable if the cluster's images do not offer the operation any more.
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
		// The Operation was deleted while the job ran. Any Secret written since has an owner
		// reference to it and is garbage collected.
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

// outcomeInto writes the redacted outcome to o's status. If it has material versions, the Stale
// condition becomes Current.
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

// setCondition sets o's Progressing condition for its current generation. It is True while o is
// Pending or Running.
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

// setStale sets o's Stale condition and reports whether its status or reason changed.
func setStale(o *v1.Operation, status metav1.ConditionStatus, reason, msg string) bool {
	before := meta.FindStatusCondition(o.Status.Conditions, v1.ConditionStale)
	changed := before == nil || before.Status != status || before.Reason != reason
	meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{Type: v1.ConditionStale, Status: status,
		Reason: reason, Message: msg, ObservedGeneration: o.Generation})
	return changed
}

// setOperationStatus changes the status of the Operation op and retries after a conflict. If op was
// deleted, it returns NotFound, even when another Operation has taken the name, so a job never
// writes into the wrong Operation.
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

// writeSecret writes data under the key k of the Secret name, which it creates if needed. It fails
// for a Secret that op does not own.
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

// operationOutputs lists the run Operations of a cluster that record material versions, for the
// rotation driver: a rotation does not finish while one of them is stale. It bypasses the cache to
// see a refresh that just ended.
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

// issuedBy describes which value of each material issues now, for example "ca issued by
// sha256:c07a9f1342be".
func issuedBy(vs []v1.MaterialVersion) string {
	parts := make([]string, 0, len(vs))
	for _, v := range vs {
		parts = append(parts, v.Name+" issued by "+v.Issuer)
	}
	return strings.Join(parts, ", ")
}

// guardChanges compares the guards of a rotation. It returns those that are new in after, those
// that have become overdue, and those that have passed because after does not list them any more.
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

// OperationReconciler decides about each Operation with ops.Decide and starts its job. It explains
// the current state in the phase and the Progressing condition.
//
// A run Operation with recorded material versions also gets a Stale condition, and is run again
// when its outputs become stale. Operations that the controller created itself are deleted History
// after they finished.
//
// An Operation is reconciled when it, another Operation of its cluster or the Cluster changes, and
// when its job ends. The Cluster changes, for example, when a run ends and frees the Lease, or when
// the store's trust changes.
type OperationReconciler struct {
	Client client.Client
	// SecretReader is the manager's API reader, which bypasses the cache. It reads the cluster's
	// store, and an Operation before the reconciler decides about it.
	SecretReader client.Reader
	Recorder     events.EventRecorder
	Ops          *runs.Manager[ops.Job]
	// RetryAfter is how long to wait after a failed attempt. LeaseRetry is how soon to try again
	// when another executor held the Lease. Retry is how soon to read a store again that could not
	// be read. History is how long the controller keeps its own Operations after they finished.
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

// ofCluster returns requests for all Operations of a Cluster, or of the cluster of an Operation.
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

// JobEnded is the operation manager's Ended callback. It reconciles the Operation immediately after
// its job has ended. If the queue is full, the event is dropped and the Operation is reconciled at
// the next change in its cluster.
func (r *OperationReconciler) JobEnded(key client.ObjectKey, _ ops.Job, _ error) {
	select {
	case r.ended <- event.GenericEvent{Object: &v1.Operation{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}}}:
	default:
	}
}

// Reconcile handles one Operation: it decides what to do about it with ops.Decide and does it.
func (r *OperationReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var op v1.Operation
	if err := r.Client.Get(ctx, req.NamespacedName, &op); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if result, done, err := r.settled(ctx, &op); done {
		return result, err
	}
	// The cache may not have the end of a job that just ended, and the Operation would be started
	// again. A job writes its end before it stops being active, so if none is active, a read past
	// the cache has it.
	_, active := r.Ops.Active(req.NamespacedName)
	if !active {
		var current v1.Operation
		if err := r.SecretReader.Get(ctx, req.NamespacedName, &current); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		op = current
		if result, done, err := r.settled(ctx, &op); done {
			return result, err
		}
	}
	s := ops.State{Op: ops.OpOf(&op), Active: active, Now: time.Now(), RetryAfter: r.RetryAfter}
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
		// The job sets the reason Refreshing itself.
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

// settled reports whether nothing is left to decide about op, and returns the result of the
// reconcile if so. It deletes an Operation that has expired. A succeeded run Operation with recorded
// versions is not settled: its Stale condition follows the store, and it may need a refresh.
func (r *OperationReconciler) settled(ctx context.Context, op *v1.Operation) (ctrl.Result, bool, error) {
	o := ops.OpOf(op)
	gone, after := ops.Expired(o, r.History, time.Now())
	if gone {
		return ctrl.Result{}, true, client.IgnoreNotFound(r.Client.Delete(ctx, op, client.Preconditions{UID: &op.UID}))
	}
	done := o.Ended() && (op.Spec.Run == nil || op.Status.Phase != v1.OperationSucceeded || len(op.Status.Materials) == 0)
	return ctrl.Result{RequeueAfter: after}, done, nil
}

// stale updates the Stale condition of a succeeded run Operation, and s.Op.Stale, by comparing its
// recorded versions with the store. When the store changes, so does the Cluster's status.trust,
// which triggers a reconcile. If the store cannot be read, it is read again after Retry.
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
		// No job is running, so a restart interrupted the refresh. Queue it again.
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

// decided writes the decision to the Operation's status: the Stale condition and, if the Operation
// has not ended, its phase and Progressing condition. The action End also ends the Operation. If the
// phase has changed since op was read, the decision is outdated and changes neither. That change
// triggers the next reconcile.
func (r *OperationReconciler) decided(ctx context.Context, op *v1.Operation, d ops.Decision) error {
	return client.IgnoreNotFound(setOperationStatus(ctx, r.Client, op, func(o *v1.Operation) {
		if d.Stale != "" {
			setStale(o, metav1.ConditionTrue, d.Stale, d.StaleMessage)
		}
		if ops.OpOf(o).Ended() || d.Phase == "" || o.Status.Phase != op.Status.Phase {
			return
		}
		// A job that has started in the meantime writes Running itself.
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
