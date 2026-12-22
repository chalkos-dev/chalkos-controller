package controllers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=provisions,verbs=get;list;watch

// Reasons of a Machine's Disruption condition.
const (
	// DisruptionPending: a disruption is requested, and the controller is holding the node or
	// waiting to do so.
	DisruptionPending = "Pending"
	// DisruptionApproved: the node is held, and the infrastructure may interrupt it.
	DisruptionApproved = "Approved"
	// DisruptionReturning: the request was withdrawn, and the controller waits for the node to come
	// back.
	DisruptionReturning = "Returning"
	// DisruptionDone: the node came back and was released.
	DisruptionDone = "Done"
	// DisruptionCancelled: the request was withdrawn before it was approved.
	DisruptionCancelled = "Cancelled"
)

// disruptRequest returns the reason of the Machine's disrupt request, or "" if there is none. A
// user's request takes precedence over the class's.
func disruptRequest(m *v1.Machine) string {
	return cmp.Or(m.Annotations[api.AnnotationDisrupt], m.Annotations[api.AnnotationDisruptRequested])
}

// disruptName returns the name of the Machine's disrupt Operation.
func disruptName(machine string) string { return machine + "-disrupt" }

// setDisruption sets the Machine's Disruption condition and reports whether its reason or
// message changed.
func setDisruption(ctx context.Context, c client.Client, key client.ObjectKey, status metav1.ConditionStatus, reason, msg string) (bool, error) {
	return setDisruptionUnless(ctx, c, key, status, reason, msg, nil)
}

// setPending sets the Machine's Disruption condition to Pending with msg. It changes nothing if the
// disrupt Operation has approved the node in the meantime, because from then on the Operation
// writes the condition.
func setPending(ctx context.Context, c client.Client, key client.ObjectKey, msg string) (bool, error) {
	return setDisruptionUnless(ctx, c, key, metav1.ConditionTrue, DisruptionPending, msg, func(_ *v1.Machine, old *metav1.Condition) bool {
		return old != nil && old.Status == metav1.ConditionTrue && (old.Reason == DisruptionApproved || old.Reason == DisruptionReturning)
	})
}

// endDisruption sets the Machine's Disruption condition to False with reason and msg when the
// disrupt Operation op ends.
//
// It changes nothing if another disrupt Operation of the Machine in the same cluster has started
// and not ended. That Operation may be holding the node, and the end of an older one must not
// overwrite this.
//
// The Operations are read past the cache and after the Machine. If another Operation writes the
// Machine in between, the write here fails with a conflict and is retried.
func endDisruption(ctx context.Context, c client.Client, reader client.Reader, key client.ObjectKey, op, reason, msg string) (bool, error) {
	var listErr error
	changed, err := setDisruptionUnless(ctx, c, key, metav1.ConditionFalse, reason, msg, func(m *v1.Machine, old *metav1.Condition) bool {
		if old == nil || old.Status != metav1.ConditionTrue {
			return false
		}
		var list v1.OperationList
		if listErr = reader.List(ctx, &list, client.InNamespace(key.Namespace)); listErr != nil {
			return true
		}
		return slices.ContainsFunc(list.Items, func(o v1.Operation) bool {
			ended := o.Status.Phase == v1.OperationSucceeded || o.Status.Phase == v1.OperationFailed || o.DeletionTimestamp != nil
			return o.Name != op && o.Spec.Disrupt != nil && o.Spec.Disrupt.Name == key.Name &&
				o.Spec.ClusterRef.Name == m.Spec.ClusterRef.Name && o.Status.Started != nil && !ended
		})
	})
	return changed, errors.Join(err, listErr)
}

// setDisruptionUnless works like setDisruption, but changes nothing if keep returns true for the
// Machine and its current condition.
func setDisruptionUnless(ctx context.Context, c client.Client, key client.ObjectKey, status metav1.ConditionStatus, reason, msg string, keep func(*v1.Machine, *metav1.Condition) bool) (bool, error) {
	changed := false
	err := setMachineStatus(ctx, c, key, func(m *v1.Machine) {
		old := meta.FindStatusCondition(m.Status.Conditions, api.ConditionDisruption)
		if changed = old == nil || old.Status != status || old.Reason != reason || old.Message != msg; !changed || keep != nil && keep(m, old) {
			changed = false
			return
		}
		condition(m, api.ConditionDisruption, status, reason, msg)
	})
	return changed, err
}

// disruption handles a Machine's disrupt request.
//
// If the node was never installed, there is nothing to hold and the request is approved
// immediately. Otherwise it creates the Operation <machine>-disrupt, which holds the node, hands it
// over and releases it. Until the Operation approves the disruption, the Machine's Disruption
// condition is Pending and its message follows the Operation.
//
// If the request is withdrawn before the Operation has started, the Operation is deleted. Once it
// runs, it notices the withdrawal itself.
//
// A failed Operation is deleted --run-retry after it finished, and a succeeded one when there is a
// new request. The next reconcile then creates a new one.
func (r *MachineReconciler) disruption(ctx context.Context, m *v1.Machine) (ctrl.Result, error) {
	key := client.ObjectKeyFromObject(m)
	reason := disruptRequest(m)
	cond := meta.FindStatusCondition(m.Status.Conditions, api.ConditionDisruption)
	var op v1.Operation
	switch err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: disruptName(m.Name)}, &op); {
	case apierrors.IsNotFound(err):
		if reason == "" {
			return ctrl.Result{}, r.disruptionWithout(ctx, m, cond)
		}
		return r.disruptionRequested(ctx, m, reason)
	case err != nil:
		return ctrl.Result{}, err
	}
	switch {
	case op.Status.Phase == v1.OperationFailed:
		if reason == "" {
			return ctrl.Result{}, r.deleteDisruption(ctx, m, &op, metav1.ConditionFalse, DisruptionCancelled, "the request cleared after the Operation "+op.Name+" failed")
		}
		var at time.Time
		if op.Status.Finished != nil {
			at = op.Status.Finished.Time
		}
		if wait := time.Until(at.Add(r.RetryAfter)); wait > 0 {
			msg := fmt.Sprintf("Operation %s failed: %s; the controller tries again at %s", op.Name, progressMessage(&op), time.Now().Add(wait).UTC().Round(time.Second).Format(time.RFC3339))
			return ctrl.Result{RequeueAfter: wait}, r.heldBack(ctx, m, msg)
		}
		return ctrl.Result{}, r.deleteDisruption(ctx, m, &op, "", "", "")
	case op.Status.Phase == v1.OperationSucceeded:
		if err := r.disruptionFinished(ctx, m, cond, &op); err != nil {
			return ctrl.Result{}, err
		}
		if reason == "" {
			return ctrl.Result{}, nil
		}
		// Read the request past the cache. The cache may still have the old request, whose
		// withdrawal the Operation has already seen.
		var now v1.Machine
		if err := r.SecretReader.Get(ctx, key, &now); err != nil || disruptRequest(&now) == "" {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		return ctrl.Result{}, r.deleteDisruption(ctx, m, &op, "", "", "")
	case reason == "" && op.Status.Started == nil && (op.Status.Phase == "" || op.Status.Phase == v1.OperationPending):
		return ctrl.Result{}, r.deleteDisruption(ctx, m, &op, metav1.ConditionFalse, DisruptionCancelled, "the request cleared before the Operation "+op.Name+" started")
	case reason == "" || op.Status.Disruption != nil && op.Status.Disruption.Approved != nil:
		// The Operation is running or will retry. It watches the request and writes the condition
		// itself.
		return ctrl.Result{}, nil
	case op.Status.Phase == v1.OperationPaused && op.Status.Retry != nil:
		return ctrl.Result{}, r.heldBack(ctx, m, progressMessage(&op))
	}
	msg := progressMessage(&op)
	if op.Status.Phase == v1.OperationRunning {
		msg = fmt.Sprintf("Operation %s holds the node", op.Name)
		if op.Status.Last != "" {
			msg += ": " + op.Status.Last
		}
	}
	_, err := setPending(ctx, r.Client, key, msg)
	return ctrl.Result{}, err
}

// disruptionFinished sets the Machine's Disruption condition to the outcome of its succeeded
// Operation op, if the condition is still True. That happens when the Operation could not write the
// Machine, or the controller stopped before it did.
func (r *MachineReconciler) disruptionFinished(ctx context.Context, m *v1.Machine, cond *metav1.Condition, op *v1.Operation) error {
	if cond == nil || cond.Status != metav1.ConditionTrue {
		return nil
	}
	reason, msg := DisruptionDone, "the node came back and was released"
	if c := meta.FindStatusCondition(op.Status.Conditions, v1.ConditionProgressing); c != nil && (c.Reason == ops.ReasonDone || c.Reason == ops.ReasonCancelled) {
		reason, msg = c.Reason, cmp.Or(c.Message, msg)
	}
	changed, err := endDisruption(ctx, r.Client, r.SecretReader, client.ObjectKeyFromObject(m), op.Name, reason, msg)
	if changed && err == nil {
		r.Recorder.Eventf(m, op, corev1.EventTypeNormal, "Disruption"+reason, "Disrupt", "%s", msg)
	}
	return err
}

// disruptionWithout ends the Disruption condition of a Machine that has neither a request nor an
// Operation. The outcome is Done if the disruption was approved because the node was never
// installed. If the request was still waiting for the cluster or a replacement, it is Cancelled.
func (r *MachineReconciler) disruptionWithout(ctx context.Context, m *v1.Machine, cond *metav1.Condition) error {
	if cond == nil || cond.Status != metav1.ConditionTrue {
		return nil
	}
	key := client.ObjectKeyFromObject(m)
	if cond.Reason == DisruptionApproved {
		const msg = "the request cleared; the node was not installed, so nothing was held"
		if _, err := setDisruption(ctx, r.Client, key, metav1.ConditionFalse, DisruptionDone, msg); err != nil {
			return err
		}
		r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "DisruptionDone", "Disrupt", msg)
		return nil
	}
	const msg = "the request cleared before the node was held"
	if _, err := setDisruption(ctx, r.Client, key, metav1.ConditionFalse, DisruptionCancelled, msg); err != nil {
		return err
	}
	r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "DisruptionCancelled", "Disrupt", msg)
	return nil
}

// disruptionRequested handles a request on a Machine without a disrupt Operation. It approves the
// request if the node was never installed. It waits if the cluster does not exist or has been
// released, or the Machine is being replaced. Otherwise it creates the Operation.
func (r *MachineReconciler) disruptionRequested(ctx context.Context, m *v1.Machine, reason string) (ctrl.Result, error) {
	key := client.ObjectKeyFromObject(m)
	if !ranInstalled(m) {
		changed, err := setDisruption(ctx, r.Client, key, metav1.ConditionTrue, DisruptionApproved, "the node is not installed: nothing to hold")
		if changed && err == nil {
			r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "DisruptionApproved", "Disrupt", "the node is not installed: nothing to hold; %s", reason)
		}
		return ctrl.Result{}, err
	}
	c, err := r.clusterOf(ctx, m)
	switch {
	case err != nil:
		return ctrl.Result{}, err
	case c == nil:
		_, err := setDisruption(ctx, r.Client, key, metav1.ConditionTrue, DisruptionPending,
			fmt.Sprintf("the Cluster %s that clusterRef names does not exist", m.Spec.ClusterRef.Name))
		return ctrl.Result{}, err
	case released(c):
		_, err := setDisruption(ctx, r.Client, key, metav1.ConditionTrue, DisruptionPending,
			"the controller released the cluster: remove the request, or take the cluster back")
		return ctrl.Result{}, err
	}
	switch replaced, err := r.replaced(ctx, m); {
	case err != nil:
		return ctrl.Result{}, err
	case replaced:
		_, err := setDisruption(ctx, r.Client, key, metav1.ConditionTrue, DisruptionPending, "the member is being replaced")
		return ctrl.Result{}, err
	}
	op := &v1.Operation{
		ObjectMeta: metav1.ObjectMeta{Namespace: m.Namespace, Name: disruptName(m.Name),
			Labels: map[string]string{LabelMachine: m.Name, ops.LabelCreatedBy: ops.CreatedBy}},
		Spec: v1.OperationSpec{ClusterRef: m.Spec.ClusterRef, Disrupt: &v1.NameOperation{Name: m.Name}},
	}
	if err := controllerutil.SetOwnerReference(c, op, r.Client.Scheme()); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.Client.Create(ctx, op); err != nil {
		return ctrl.Result{}, client.IgnoreAlreadyExists(err)
	}
	r.Recorder.Eventf(m, op, corev1.EventTypeNormal, "DisruptionRequested", "Disrupt", "%s; Operation %s holds the node", reason, op.Name)
	_, err = setPending(ctx, r.Client, key, fmt.Sprintf("Operation %s waits for the cluster's Lease", op.Name))
	return ctrl.Result{}, err
}

// replaced reports whether the Machine is being replaced: it has a replace request, or its
// Provision has recorded a reason for replacing the member.
func (r *MachineReconciler) replaced(ctx context.Context, m *v1.Machine) (bool, error) {
	if replaceReason(m) != "" {
		return true, nil
	}
	name := m.Labels[api.LabelProvision]
	if name == "" {
		return false, nil
	}
	var p api.Provision
	if err := r.Client.Get(ctx, client.ObjectKey{Namespace: m.Namespace, Name: name}, &p); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	return slices.ContainsFunc(p.Status.Members, func(pm api.ProvisionMember) bool { return pm.Name == m.Name && pm.ReplaceReason != "" }), nil
}

// heldBack sets the Machine's Disruption condition to Pending. msg says why the hold failed and
// when the controller tries again. The event DisruptionHeldBack is recorded once per message.
func (r *MachineReconciler) heldBack(ctx context.Context, m *v1.Machine, msg string) error {
	changed, err := setPending(ctx, r.Client, client.ObjectKeyFromObject(m), msg)
	if changed && err == nil {
		r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, "DisruptionHeldBack", "Disrupt", "%s", msg)
	}
	return err
}

// deleteDisruption deletes the Machine's disrupt Operation op. If reason is set, it also updates
// the Machine's Disruption condition and records the event Disruption<reason>.
func (r *MachineReconciler) deleteDisruption(ctx context.Context, m *v1.Machine, op *v1.Operation, status metav1.ConditionStatus, reason, msg string) error {
	if err := r.Client.Delete(ctx, op, client.Preconditions{UID: &op.UID}); client.IgnoreNotFound(err) != nil {
		return err
	}
	if reason == "" {
		return nil
	}
	if _, err := setDisruption(ctx, r.Client, client.ObjectKeyFromObject(m), status, reason, msg); err != nil {
		return err
	}
	r.Recorder.Eventf(m, nil, corev1.EventTypeNormal, "Disruption"+reason, "Disrupt", "%s", msg)
	return nil
}

// progressMessage describes what op is waiting for or which error it had, from its Progressing
// condition or its retry record.
func progressMessage(op *v1.Operation) string {
	if r := op.Status.Retry; r != nil && op.Status.Phase == v1.OperationPaused {
		if c := meta.FindStatusCondition(op.Status.Conditions, v1.ConditionProgressing); c != nil && c.Reason == ops.ReasonRetryWait {
			return fmt.Sprintf("Operation %s: %s", op.Name, c.Message)
		}
		return fmt.Sprintf("Operation %s: the hold failed: %s; the controller tries again", op.Name, r.Error)
	}
	if c := meta.FindStatusCondition(op.Status.Conditions, v1.ConditionProgressing); c != nil && c.Message != "" {
		return fmt.Sprintf("Operation %s: %s", op.Name, c.Message)
	}
	return fmt.Sprintf("Operation %s waits for the cluster's Lease", op.Name)
}

// machineDisruption implements ops.Disruption for a disrupt Operation. It reads the request from
// the Machine past the cache, and writes the Machine's Disruption condition and events and the
// Operation's status.disruption.
type machineDisruption struct {
	client   client.Client
	reader   client.Reader
	recorder events.EventRecorder
	op       client.ObjectKey
	// opUID is the UID of the Operation that the job was started for.
	opUID   types.UID
	machine client.ObjectKey
	store   *ops.DisruptionStore
}

var _ ops.Disruption = (*machineDisruption)(nil)

func (d *machineDisruption) Requested(ctx context.Context) (string, error) {
	var m v1.Machine
	if err := d.reader.Get(ctx, d.machine, &m); err != nil {
		// A deleted Machine has no request.
		return "", client.IgnoreNotFound(err)
	}
	return disruptRequest(&m), nil
}

func (d *machineDisruption) State(ctx context.Context) (approved, returned time.Time, err error) {
	s, err := operationDisruption{client: d.client, reader: d.reader, key: d.op, uid: d.opUID}.Disruption(ctx)
	if err != nil || s == nil {
		return approved, returned, err
	}
	if s.Approved != nil {
		approved = s.Approved.Time
	}
	if s.Returned != nil {
		returned = s.Returned.Time
	}
	return approved, returned, nil
}

// Approve writes the Machine's condition first and the Operation's status second. An approval is
// not repeated when the Operation resumes, so the class must have seen it before it is recorded
// there.
func (d *machineDisruption) Approve(ctx context.Context, reason string) error {
	return d.mark(ctx, DisruptionApproved, "DisruptionApproved", "the node is held; the infrastructure may interrupt it: "+reason,
		func(s *v1.OperationDisruption, now *metav1.Time) { s.Approved = now })
}

// Recover returns the time of the approval that the Operation gave before it was interrupted, or
// zero if there was none. It handles the case where the Machine's condition was written but
// status.disruption.approved was not, and then sets the latter to the current time.
//
// The Machine's condition can be trusted because no other Operation runs for this Machine.
func (d *machineDisruption) Recover(ctx context.Context) (time.Time, error) {
	var m v1.Machine
	if err := d.reader.Get(ctx, d.machine, &m); err != nil {
		return time.Time{}, client.IgnoreNotFound(err)
	}
	c := meta.FindStatusCondition(m.Status.Conditions, api.ConditionDisruption)
	if c == nil || c.Status != metav1.ConditionTrue || c.Reason != DisruptionApproved && c.Reason != DisruptionReturning {
		return time.Time{}, nil
	}
	var approved time.Time
	err := operationDisruption{client: d.client, reader: d.reader, key: d.op, uid: d.opUID}.UpdateDisruption(ctx, func(s *v1.OperationDisruption) error {
		if s.Approved == nil {
			// Round to seconds, like the status does, so that a later Recover returns the same
			// time.
			now := metav1.Now().Rfc3339Copy()
			s.Approved = &now
		}
		approved = s.Approved.Time
		return nil
	})
	return approved, err
}

func (d *machineDisruption) Returned(ctx context.Context) error {
	return d.mark(ctx, DisruptionReturning, "DisruptionReturned", "the request cleared; the controller waits for the node to be healthy and pass its ready gates",
		func(s *v1.OperationDisruption, now *metav1.Time) { s.Returned = now })
}

// mark sets the Machine's Disruption condition to True with reason and msg, records the event on
// the Machine, and updates status.disruption with set.
func (d *machineDisruption) mark(ctx context.Context, reason, event, msg string, set func(*v1.OperationDisruption, *metav1.Time)) error {
	if _, err := setDisruption(ctx, d.client, d.machine, metav1.ConditionTrue, reason, msg); err != nil {
		return err
	}
	d.event(ctx, corev1.EventTypeNormal, event, msg)
	now := metav1.Now()
	return operationDisruption{client: d.client, reader: d.reader, key: d.op, uid: d.opUID}.UpdateDisruption(ctx, func(s *v1.OperationDisruption) error {
		set(s, &now)
		return nil
	})
}

func (d *machineDisruption) Overdue(ctx context.Context, since time.Duration) error {
	d.event(ctx, corev1.EventTypeWarning, "DisruptionOverdue",
		fmt.Sprintf("approved for %s; the controller keeps the node held and waits for the request to clear", since.Round(time.Second)))
	return nil
}

func (d *machineDisruption) Store() engine.Store { return d.store }

// event records an event on the Machine. If the Machine cannot be read, the event is dropped.
func (d *machineDisruption) event(ctx context.Context, typ, reason, note string) {
	var m v1.Machine
	if err := d.reader.Get(ctx, d.machine, &m); err != nil {
		return
	}
	d.recorder.Eventf(&m, nil, typ, reason, "Disrupt", "%s", note)
}

// operationDisruption reads and writes an Operation's status.disruption past the cache, so that a
// save's version check is made against the last save.
type operationDisruption struct {
	client client.Client
	reader client.Reader
	key    client.ObjectKey
	// uid is the UID of the Operation that the job was started for. If another Operation has taken
	// its name, the original counts as NotFound.
	uid types.UID
}

// get reads the Operation that the job was started for.
func (o operationDisruption) get(ctx context.Context, op *v1.Operation) error {
	if err := o.reader.Get(ctx, o.key, op); err != nil {
		return err
	}
	if op.UID != o.uid {
		return apierrors.NewNotFound(v1.GroupVersion.WithResource("operations").GroupResource(), o.key.Name)
	}
	return nil
}

var _ ops.DisruptionOp = operationDisruption{}

func (o operationDisruption) Disruption(ctx context.Context) (*v1.OperationDisruption, error) {
	var op v1.Operation
	if err := o.get(ctx, &op); err != nil {
		return nil, err
	}
	return op.Status.Disruption, nil
}

func (o operationDisruption) UpdateDisruption(ctx context.Context, change func(*v1.OperationDisruption) error) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var op v1.Operation
		if err := o.get(ctx, &op); err != nil {
			return err
		}
		before := op.DeepCopy()
		if op.Status.Disruption == nil {
			op.Status.Disruption = &v1.OperationDisruption{}
		}
		if err := change(op.Status.Disruption); err != nil {
			return err
		}
		return patchStatus(ctx, o.client, &op, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}), before.Status, op.Status)
	})
}

// disruptionEnded updates the Machine after its disrupt Operation succeeded. It sets the Disruption
// condition to False with the outcome's reason, Done or Cancelled, and records an event.
func disruptionEnded(ctx context.Context, c client.Client, reader client.Reader, recorder events.EventRecorder, op *v1.Operation, out ops.Outcome) error {
	key := client.ObjectKey{Namespace: op.Namespace, Name: op.Spec.Disrupt.Name}
	if changed, err := endDisruption(ctx, c, reader, key, op.Name, out.Reason, out.Message); err != nil || !changed {
		return err
	}
	var m v1.Machine
	if err := c.Get(ctx, key, &m); err != nil {
		return client.IgnoreNotFound(err)
	}
	recorder.Eventf(&m, op, corev1.EventTypeNormal, "Disruption"+out.Reason, "Disrupt", "%s", out.Message)
	return nil
}
