// Package ops runs the controller's Operations through chalkos's SDK: rotations, changes of the
// revocation lists, node removal, certificate renewal and flavor operations, each on one cluster.
// Decide says when an Operation runs. It knows no Kubernetes client.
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

// LabelCreatedBy marks the Operations the controller creates itself, with the value CreatedBy:
// they are deleted once the history passed since they finished.
const (
	LabelCreatedBy = "fleet.chalkos.dev/created-by"
	CreatedBy      = "chalkos-controller"
)

// KindOf is the kind of the spec; a revoke with retire is KindRetire.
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

// Subresource is the virtual subresource of operations that authorizes the spec's kind, as the
// ValidatingAdmissionPolicy checks it: core.<kind>, or <flavor>.<operation> for a flavor's.
func Subresource(spec v1.OperationSpec) string {
	if spec.Run != nil {
		return strings.Replace(spec.Run.Operation, "/", ".", 1)
	}
	return "core." + string(KindOf(spec))
}

// Target is a rotation's target as chalkctl rotate names it: <cluster>/<name>.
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

// The reasons of the Operation's Progressing condition.
const (
	ReasonQueued       = "Queued"
	ReasonLeaseHeld    = "LeaseHeld"
	ReasonRotationRuns = "RotationRuns"
	ReasonRunning      = "Running"
	// ReasonGuard is a rotation whose finish waits at guards; ReasonGuardOverdue one of whose
	// guards has held longer than its flavor expects.
	ReasonGuard        = "Guard"
	ReasonGuardOverdue = "GuardOverdue"
	ReasonRetryWait    = "RetryWait"
	ReasonSucceeded    = "Succeeded"
	ReasonFailed       = "Failed"
	// ReasonEnded is a rotation the store no longer records, which ended outside the Operation,
	// as with chalkctl rotate --finish, or whose end the Operation's status missed.
	ReasonEnded = "Ended"
	// ReasonClusterUnknown is an Operation whose clusterRef names no Cluster of the namespace.
	ReasonClusterUnknown = "ClusterUnknown"
	// ReasonClusterPaused is an Operation whose cluster is paused: the controller starts no job of
	// it until the cluster is unpaused; one that runs goes on.
	ReasonClusterPaused = "ClusterPaused"
)

// The reasons of a run Operation's Stale condition: False with ReasonCurrent, True with the
// others. A refresh is queued while MaterialsChanged, holds the Lease while Refreshing, waits
// --run-retry after RefreshFailed, and is not tried while NotRefreshable: the cluster's images
// no longer declare the operation, its outputs or its derivesFrom.
const (
	ReasonCurrent          = "Current"
	ReasonMaterialsChanged = "MaterialsChanged"
	ReasonRefreshing       = "Refreshing"
	ReasonRefreshFailed    = "RefreshFailed"
	ReasonNotRefreshable   = "NotRefreshable"
)

// Op is what Decide, Queued and Expired read of an Operation.
type Op struct {
	Name, UID string
	Created   time.Time
	Spec      v1.OperationSpec
	Status    v1.OperationStatus
	// Reason is the reason of its Progressing condition.
	Reason string
	// Stale is the reason of its Stale condition while it is True; empty while it is False or
	// absent.
	Stale string
	// ControllerMade is set for an Operation the controller created, as a Machine's removal.
	ControllerMade bool
}

// OpOf is what Decide reads of o.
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

// before orders Operations: the older first, then by name.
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

// Wants reports whether the Operation waits for its cluster's Lease or holds it: new, Pending in
// the queue, for the Lease or for its paused cluster, Running, or a run Operation that succeeded whose stale outputs wait
// for their refresh or are being refreshed. One at its guards, one waiting for a recorded
// rotation, one waiting to retry and one that ended otherwise hold nothing back.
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

// Queued is the name of the oldest Operation of ops on the cluster that wants its Lease; "" for
// none.
func Queued(ops []Op, cluster string) string {
	first := oldest(ops, func(o Op) bool { return o.Spec.ClusterRef.Name == cluster && Wants(o) })
	if first == nil {
		return ""
	}
	return first.Name
}

// oldest is the oldest Operation of ops that keep holds for; nil for none.
func oldest(ops []Op, keep func(Op) bool) *Op {
	var first *Op
	for i, o := range ops {
		if keep(o) && (first == nil || o.before(*first)) {
			first = &ops[i]
		}
	}
	return first
}

// Expired reports whether the Operation is one the controller made that finished longer than
// history ago, and how long until it is otherwise; zero for one that never expires.
func Expired(o Op, history time.Duration, now time.Time) (bool, time.Duration) {
	if !o.ControllerMade || !o.Ended() || o.Status.Finished == nil {
		return false, 0
	}
	left := o.Status.Finished.Add(history).Sub(now)
	return left <= 0, max(left, 0)
}
