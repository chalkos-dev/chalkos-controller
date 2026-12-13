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
	// DisruptionPending: a request stands; the controller holds the node, or waits to.
	DisruptionPending = "Pending"
	// DisruptionApproved: the node is held, and the infrastructure may interrupt it.
	DisruptionApproved = "Approved"
	// DisruptionReturning: the request cleared; the controller waits for the node to come back.
	DisruptionReturning = "Returning"
	// DisruptionDone: the node came back and was released.
	DisruptionDone = "Done"
	// DisruptionCancelled: the request cleared before approval.
	DisruptionCancelled = "Cancelled"
)

// disruptRequest is the reason of the Machine's disrupt request, the user's before the class's;
// "" for none.
func disruptRequest(m *v1.Machine) string {
	return cmp.Or(m.Annotations[api.AnnotationDisrupt], m.Annotations[api.AnnotationDisruptRequested])
}

// disruptName is the name of the Machine's disrupt Operation.
func disruptName(machine string) string { return machine + "-disrupt" }

// setDisruption sets the Machine's Disruption condition and reports whether its reason or
// message changed.
func setDisruption(ctx context.Context, c client.Client, key client.ObjectKey, status metav1.ConditionStatus, reason, msg string) (bool, error) {
	return setDisruptionUnless(ctx, c, key, status, reason, msg, nil)
}

// setPending sets the Machine's Disruption condition Pending with msg, unless the disrupt
// Operation approved the node meanwhile: from then on the Operation writes the condition.
func setPending(ctx context.Context, c client.Client, key client.ObjectKey, msg string) (bool, error) {
	return setDisruptionUnless(ctx, c, key, metav1.ConditionTrue, DisruptionPending, msg, func(_ *v1.Machine, old *metav1.Condition) bool {
		return old != nil && old.Status == metav1.ConditionTrue && (old.Reason == DisruptionApproved || old.Reason == DisruptionReturning)
	})
}

// endDisruption sets the Machine's Disruption condition False with reason and msg at the end of
// the disrupt Operation op, unless the condition is True while another disrupt Operation of the
// Machine's cluster holds it: one that started and has not ended. The end of an older Operation
// never overwrites the hold of a newer one; one that ended or never started holds nothing. The
// Operations are read past the cache after the Machine, whose write conflicts if another
// Operation wrote it since.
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

// setDisruptionUnless is setDisruption, which leaves alone a Machine and condition keep reports
// true for.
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

// disruption is the Machine reconciler's step for disrupt requests. A request on a Machine whose
// node was never installed is approved at once: nothing is there to hold. Otherwise the step
// creates the Operation <machine>-disrupt, which holds the node, hands it over and releases it,
// and keeps the Machine's Disruption condition Pending until the Operation approved it, with a
// message that follows the Operation. A request that clears while the Operation waits in the queue
// deletes it; one that clears while it runs is the Operation's to see. A failed Operation is
// deleted --run-retry after it finished, and one that succeeded when a new request comes, so the
// next pass creates a new one.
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
		// A request on the Machine as the API server has it now: the cache may still show the one
		// the Operation saw clear.
		var now v1.Machine
		if err := r.SecretReader.Get(ctx, key, &now); err != nil || disruptRequest(&now) == "" {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		return ctrl.Result{}, r.deleteDisruption(ctx, m, &op, "", "", "")
	case reason == "" && op.Status.Started == nil && (op.Status.Phase == "" || op.Status.Phase == v1.OperationPending):
		return ctrl.Result{}, r.deleteDisruption(ctx, m, &op, metav1.ConditionFalse, DisruptionCancelled, "the request cleared before the Operation "+op.Name+" started")
	case reason == "" || op.Status.Disruption != nil && op.Status.Disruption.Approved != nil:
		// The Operation runs, or retries: it sees the request and writes the condition itself.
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

// disruptionFinished ends the Machine's Disruption condition with the outcome of its succeeded
// Operation op while the condition is still True: an Operation whose write of the Machine failed,
// or a controller that stopped before it, left the Machine behind.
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

// disruptionWithout ends the Disruption condition of a Machine without a request or an Operation:
// a node never installed was approved and is done; a request that waited for the cluster or the
// replacement is cancelled.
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

// disruptionRequested acts on a request of a Machine without a disrupt Operation: it approves one
// whose node was never installed, waits while the controller released the cluster or the Machine
// is replaced, and creates the Operation otherwise.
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

// replaced reports whether the Machine is being replaced: it carries a replace request, or its
// Provision recorded why its member is replaced.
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

// heldBack sets the Machine's Disruption condition Pending with msg, which says why the hold
// failed and when the controller tries again, and records DisruptionHeldBack once per message.
func (r *MachineReconciler) heldBack(ctx context.Context, m *v1.Machine, msg string) error {
	changed, err := setPending(ctx, r.Client, client.ObjectKeyFromObject(m), msg)
	if changed && err == nil {
		r.Recorder.Eventf(m, nil, corev1.EventTypeWarning, "DisruptionHeldBack", "Disrupt", "%s", msg)
	}
	return err
}

// deleteDisruption deletes the Machine's disrupt Operation op and, when reason is set, ends the
// Machine's Disruption condition with it, with the event Disruption<reason>.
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

// progressMessage is the message of op's Progressing condition, or its error: what it waits for.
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

// machineDisruption is the ops.Disruption of a disrupt Operation: it reads the request of the
// Machine the Operation names past the cache, and writes the Machine's Disruption condition, its
// events and the Operation's status.disruption.
type machineDisruption struct {
	client   client.Client
	reader   client.Reader
	recorder events.EventRecorder
	op       client.ObjectKey
	// opUID is the UID of the Operation op the job started with.
	opUID   types.UID
	machine client.ObjectKey
	store   *ops.DisruptionStore
}

var _ ops.Disruption = (*machineDisruption)(nil)

func (d *machineDisruption) Requested(ctx context.Context) (string, error) {
	var m v1.Machine
	if err := d.reader.Get(ctx, d.machine, &m); err != nil {
		// A Machine that is gone asks for nothing.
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

// Approve writes the Machine's condition before the Operation's status: an Operation that
// records the approval, which a resume does not give again, has shown it to the class.
func (d *machineDisruption) Approve(ctx context.Context, reason string) error {
	return d.mark(ctx, DisruptionApproved, "DisruptionApproved", "the node is held; the infrastructure may interrupt it: "+reason,
		func(s *v1.OperationDisruption, now *metav1.Time) { s.Approved = now })
}

// Recover stamps status.disruption.approved, unless it is there, when the Machine's Disruption
// condition is Approved or Returning: the Operation resumes a run that held the node, and no other
// Operation of the Machine runs, so the approval the Machine shows is the one it published before
// it stopped. The stamp is the time of the recovery.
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
			// To the second, as the status keeps it, so a later Recover returns the same time.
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

// mark sets the Machine's Disruption condition True with reason and msg, records the event on it,
// and stamps status.disruption with set.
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

// event records an event on the Machine; a Machine that cannot be read gets none.
func (d *machineDisruption) event(ctx context.Context, typ, reason, note string) {
	var m v1.Machine
	if err := d.reader.Get(ctx, d.machine, &m); err != nil {
		return
	}
	d.recorder.Eventf(&m, nil, typ, reason, "Disrupt", "%s", note)
}

// operationDisruption is an Operation's status.disruption, read and written past the cache, so a
// save's version check sees the last save.
type operationDisruption struct {
	client client.Client
	reader client.Reader
	key    client.ObjectKey
	// uid is the UID of the Operation the job started with: one that replaced it since counts as
	// gone, NotFound.
	uid types.UID
}

// get reads the Operation of the job.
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

// disruptionEnded writes the end of a disrupt Operation that succeeded into its Machine: the
// Disruption condition False with the outcome's reason, Done or Cancelled, and its event.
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
