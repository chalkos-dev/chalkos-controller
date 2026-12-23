// The comments // --8<-- mark the section the docs include.

// Package ops runs the controller's Operations through the chalkos SDK: rotations, changes to the
// revocation lists, node removal, certificate renewal and flavor operations. Each Operation belongs
// to one cluster. Decide says when an Operation runs. The package does not use a Kubernetes client.
package ops

import (
	"fmt"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// Kind is what an Operation does.
type Kind string

const (
	KindRotate   Kind = "rotate"
	KindRevoke   Kind = "revoke"
	KindRetire   Kind = "retire"
	KindUnrevoke Kind = "unrevoke"
	KindPrune    Kind = "prune-revoked"
	KindRemove   Kind = "remove"
	KindRenew    Kind = "renew"
	KindRun      Kind = "run"
	KindDisrupt  Kind = "disrupt"
)

// LabelCreatedBy marks Operations that the controller created itself. Its value is CreatedBy. The
// controller deletes these Operations once the configured history has passed since they finished.
const (
	LabelCreatedBy = "fleet.chalkos.dev/created-by"
	CreatedBy      = "chalkos-controller"
)

// KindOf returns the kind of the spec. A revoke with retire set is KindRetire.
func KindOf(spec v1.OperationSpec) Kind {
	switch {
	case spec.Rotate != nil:
		return KindRotate
	case spec.Revoke != nil && spec.Revoke.Retire:
		return KindRetire
	case spec.Revoke != nil:
		return KindRevoke
	case spec.Unrevoke != nil:
		return KindUnrevoke
	case spec.PruneRevoked != nil:
		return KindPrune
	case spec.Remove != nil:
		return KindRemove
	case spec.Renew != nil:
		return KindRenew
	case spec.Run != nil:
		return KindRun
	case spec.Disrupt != nil:
		return KindDisrupt
	}
	return ""
}

// Subresource returns the virtual subresource of operations that authorises the spec's kind:
// core.<kind>, or <flavor>.<operation> for a flavor operation. The ValidatingAdmissionPolicy checks
// the same name.
func Subresource(spec v1.OperationSpec) string {
	if spec.Run != nil {
		return strings.Replace(spec.Run.Operation, "/", ".", 1)
	}
	return "core." + string(KindOf(spec))
}

// Target returns the rotation's target in chalkctl rotate's form: <cluster>/<name>.
func Target(spec v1.OperationSpec) string { return spec.ClusterRef.Name + "/" + spec.Rotate.Target }

// Describe says what the spec does, for status.operation.
func Describe(spec v1.OperationSpec) string {
	c := spec.ClusterRef.Name
	switch k := KindOf(spec); k {
	case KindRotate:
		return "rotate " + Target(spec)
	case KindRevoke, KindRetire:
		return fmt.Sprintf("%s %s on %s", k, spec.Revoke.Name, c)
	case KindUnrevoke:
		return fmt.Sprintf("unrevoke %s on %s", spec.Unrevoke.Name, c)
	case KindPrune:
		return fmt.Sprintf("%s on %s", KindPrune, c)
	case KindRemove:
		return fmt.Sprintf("remove %s from %s", spec.Remove.Name, c)
	case KindRenew:
		if spec.Renew.All {
			return "renew every node of " + c
		}
		return fmt.Sprintf("renew %s of %s", strs.And(spec.Renew.Nodes), c)
	case KindRun:
		return fmt.Sprintf("run %s on %s", spec.Run.Operation, c)
	case KindDisrupt:
		return fmt.Sprintf("disrupt %s on %s", spec.Disrupt.Name, c)
	}
	return ""
}

// Reasons of the Operation's Progressing condition.
const (
	ReasonQueued       = "Queued"
	ReasonLeaseHeld    = "LeaseHeld"
	ReasonRotationRuns = "RotationRuns"
	ReasonRunning      = "Running"
	// ReasonGuard means the finish of a rotation waits at guards. ReasonGuardOverdue means one of
	// these guards has blocked for longer than its flavor expects.
	ReasonGuard        = "Guard"
	ReasonGuardOverdue = "GuardOverdue"
	ReasonRetryWait    = "RetryWait"
	ReasonSucceeded    = "Succeeded"
	ReasonFailed       = "Failed"
	// ReasonEnded means the rotation is no longer recorded in the store. It either ended outside
	// the Operation, for example with chalkctl rotate --finish, or the Operation's status missed
	// its end.
	ReasonEnded = "Ended"
	// ReasonClusterUnknown means the Cluster in clusterRef does not exist in the namespace.
	ReasonClusterUnknown = "ClusterUnknown"
	// ReasonClusterPaused means the Operation's cluster is paused. The controller starts no job for
	// it until the cluster is unpaused. A running job continues.
	ReasonClusterPaused = "ClusterPaused"
)

// Reasons of a run Operation's Stale condition. The condition is False with ReasonCurrent and True
// with the others:
//
//   - MaterialsChanged: a refresh is queued.
//   - Refreshing: the refresh has the Lease.
//   - RefreshFailed: the next refresh waits for --run-retry.
//   - NotRefreshable: there is no refresh, because the cluster's images no longer declare the
//     operation, its outputs or its derivesFrom.
const (
	ReasonCurrent          = "Current"
	ReasonMaterialsChanged = "MaterialsChanged"
	ReasonRefreshing       = "Refreshing"
	ReasonRefreshFailed    = "RefreshFailed"
	ReasonNotRefreshable   = "NotRefreshable"
)

// Op is the part of an Operation that Decide, Queued and Expired use.
type Op struct {
	Name, UID string
	Created   time.Time
	Spec      v1.OperationSpec
	Status    v1.OperationStatus
	// Reason is the reason of the Progressing condition.
	Reason string
	// Stale is the reason of the Stale condition if that is True, and empty otherwise.
	Stale string
	// ControllerMade is true if the controller created the Operation, for example to remove a
	// Machine.
	ControllerMade bool
}

// OpOf converts o to an Op.
func OpOf(o *v1.Operation) Op {
	op := Op{Name: o.Name, UID: string(o.UID), Created: o.CreationTimestamp.Time, Spec: o.Spec, Status: o.Status,
		ControllerMade: o.Labels[LabelCreatedBy] == CreatedBy}
	for _, c := range o.Status.Conditions {
		switch {
		case c.Type == v1.ConditionProgressing:
			op.Reason = c.Reason
		case c.Type == v1.ConditionStale && c.Status == metav1.ConditionTrue:
			op.Stale = c.Reason
		}
	}
	return op
}

// before orders Operations by age, oldest first, and then by name.
func (o Op) before(p Op) bool {
	if !o.Created.Equal(p.Created) {
		return o.Created.Before(p.Created)
	}
	return o.Name < p.Name
}

// Ended reports whether the Operation succeeded or failed.
func (o Op) Ended() bool {
	return o.Status.Phase == v1.OperationSucceeded || o.Status.Phase == v1.OperationFailed
}

// --8<-- [start:wants]

// Wants reports whether the Operation has the cluster's Lease or is waiting for it. That is true if
// it is:
//
//   - new or Running
//   - Pending because of the queue, the Lease or a paused cluster
//   - a succeeded run Operation whose stale outputs are being refreshed or wait for it
//
// Other Operations do not block the queue. Examples are a rotation at its guards or waiting for a
// recorded rotation, and an Operation that waits to retry.
func Wants(o Op) bool {
	switch o.Status.Phase {
	case "", v1.OperationRunning:
		return true
	case v1.OperationPending:
		return o.Reason == ReasonQueued || o.Reason == ReasonLeaseHeld || o.Reason == ReasonClusterPaused || o.Reason == ""
	case v1.OperationSucceeded:
		return o.Spec.Run != nil && (o.Stale == ReasonMaterialsChanged || o.Stale == ReasonRefreshing)
	}
	return false
}

// --8<-- [end:wants]

// Queued returns the name of the oldest Operation of the cluster that wants its Lease, or "" if
// there is none.
func Queued(ops []Op, cluster string) string {
	first := oldest(ops, func(o Op) bool { return o.Spec.ClusterRef.Name == cluster && Wants(o) })
	if first == nil {
		return ""
	}
	return first.Name
}

// oldest returns the oldest Operation in ops for which keep returns true, or nil if there is none.
func oldest(ops []Op, keep func(Op) bool) *Op {
	var first *Op
	for i, o := range ops {
		if keep(o) && (first == nil || o.before(*first)) {
			first = &ops[i]
		}
	}
	return first
}

// Expired reports whether the controller created the Operation and it finished longer than history
// ago. Otherwise it returns how long until then, or zero if the Operation never expires.
func Expired(o Op, history time.Duration, now time.Time) (bool, time.Duration) {
	if !o.ControllerMade || !o.Ended() || o.Status.Finished == nil {
		return false, 0
	}
	left := o.Status.Finished.Add(history).Sub(now)
	return left <= 0, max(left, 0)
}
