package ops_test

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

var prod = v1.LocalRef{Name: "prod"}

func TestKindsAndSubresources(t *testing.T) {
	for _, c := range []struct {
		spec        v1.OperationSpec
		kind        ops.Kind
		subresource string
		describe    string
	}{
		{v1.OperationSpec{ClusterRef: prod, Rotate: &v1.RotateOperation{Target: "ca"}}, ops.KindRotate, "core.rotate", "rotate prod/ca"},
		{v1.OperationSpec{ClusterRef: prod, Revoke: &v1.RevokeOperation{Name: "cp2"}}, ops.KindRevoke, "core.revoke", "revoke cp2 on prod"},
		{v1.OperationSpec{ClusterRef: prod, Revoke: &v1.RevokeOperation{Name: "w7", Retire: true}}, ops.KindRetire, "core.retire", "retire w7 on prod"},
		{v1.OperationSpec{ClusterRef: prod, Unrevoke: &v1.NameOperation{Name: "cp2"}}, ops.KindUnrevoke, "core.unrevoke", "unrevoke cp2 on prod"},
		{v1.OperationSpec{ClusterRef: prod, PruneRevoked: &v1.PruneRevokedOperation{}}, ops.KindPrune, "core.prune-revoked", "prune-revoked on prod"},
		{v1.OperationSpec{ClusterRef: prod, Remove: &v1.NameOperation{Name: "w3"}}, ops.KindRemove, "core.remove", "remove w3 from prod"},
		{v1.OperationSpec{ClusterRef: prod, Renew: &v1.RenewOperation{All: true}}, ops.KindRenew, "core.renew", "renew every node of prod"},
		{v1.OperationSpec{ClusterRef: prod, Renew: &v1.RenewOperation{Nodes: []string{"w1", "w2"}}}, ops.KindRenew, "core.renew", "renew w1 and w2 of prod"},
		{v1.OperationSpec{ClusterRef: prod, Run: &v1.RunOperation{Operation: "kubernetes/kubeconfig"}}, ops.KindRun, "kubernetes.kubeconfig", "run kubernetes/kubeconfig on prod"},
		{v1.OperationSpec{ClusterRef: prod, Disrupt: &v1.NameOperation{Name: "w3"}}, ops.KindDisrupt, "core.disrupt", "disrupt w3 on prod"},
	} {
		if got := ops.KindOf(c.spec); got != c.kind {
			t.Errorf("%s: kind %q", c.describe, got)
		}
		if got := ops.Subresource(c.spec); got != c.subresource {
			t.Errorf("%s: subresource %q", c.describe, got)
		}
		if got := ops.Describe(c.spec); got != c.describe {
			t.Errorf("describe %q, want %q", got, c.describe)
		}
	}
}

// at is the current time in the tests.
var at = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

// opOf returns an Operation of prod in the given phase and reason, created age minutes after at.
func opOf(name string, age int, phase v1.OperationPhase, reason string) ops.Op {
	o := ops.Op{Name: name, UID: "uid-" + name, Created: at.Add(time.Duration(age) * time.Minute),
		Spec: v1.OperationSpec{ClusterRef: prod, Revoke: &v1.RevokeOperation{Name: "n1"}}}
	o.Status.Phase, o.Reason = phase, reason
	return o
}

// staleRun returns a succeeded run Operation of prod, created age minutes after at. reason is the
// reason of its Stale condition, or "" if its outputs are current.
func staleRun(name string, age int, reason string) ops.Op {
	o := opOf(name, age, v1.OperationSucceeded, ops.ReasonSucceeded)
	o.Spec = v1.OperationSpec{ClusterRef: prod, Run: &v1.RunOperation{Operation: "k8s/kubeconfig"}}
	o.Stale = reason
	return o
}

// Queued returns the oldest Operation of the cluster that has its Lease or waits for it. This
// includes a run Operation whose stale outputs wait for a refresh. It does not count Operations of
// another cluster, rotations at their guards or waiting for a recorded rotation, or ended
// Operations whose outputs are current or cannot be refreshed.
func TestQueued(t *testing.T) {
	edge := opOf("edge-only", 3, v1.OperationRunning, ops.ReasonRunning)
	edge.Spec.ClusterRef = v1.LocalRef{Name: "edge"}
	list := []ops.Op{
		opOf("paused", 0, v1.OperationPaused, ops.ReasonGuard),
		opOf("blocked", 1, v1.OperationPending, ops.ReasonRotationRuns),
		opOf("done", 2, v1.OperationSucceeded, ops.ReasonSucceeded),
		edge,
		staleRun("gone", -5, ops.ReasonNotRefreshable),
		opOf("young", 5, "", ""),
		opOf("old", 4, v1.OperationPending, ops.ReasonQueued),
		staleRun("kubeconfig", -1, ops.ReasonMaterialsChanged),
	}
	if got := ops.Queued(list, "prod"); got != "kubeconfig" {
		t.Fatalf("Queued(prod) = %q, want the stale kubeconfig", got)
	}
	if got := ops.Queued(list[:5], "prod"); got != "" {
		t.Fatalf("Queued of paused, blocked, done, edge's and gone = %q", got)
	}
	if got := ops.Queued(list[:7], "prod"); got != "old" {
		t.Fatalf("Queued without the stale kubeconfig = %q, want the older of old and young", got)
	}
}

// An Operation that waits for its paused cluster still wants the Lease. Once the cluster is
// unpaused, it goes before a run and before younger Operations.
func TestQueuedWhilePaused(t *testing.T) {
	list := []ops.Op{
		opOf("young", 5, v1.OperationPending, ops.ReasonQueued),
		opOf("held", 1, v1.OperationPending, ops.ReasonClusterPaused),
	}
	if got := ops.Queued(list, "prod"); got != "held" {
		t.Fatalf("Queued = %q, want held", got)
	}
}

// OpOf reads the reason of the Progressing condition, the reason of a True Stale condition, and the
// label of an Operation the controller created.
func TestOpOf(t *testing.T) {
	o := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Name: "w3-remove", Labels: map[string]string{ops.LabelCreatedBy: ops.CreatedBy}}}
	o.Status.Conditions = []metav1.Condition{
		{Type: v1.ConditionProgressing, Status: metav1.ConditionFalse, Reason: ops.ReasonSucceeded},
		{Type: v1.ConditionStale, Status: metav1.ConditionFalse, Reason: ops.ReasonCurrent},
	}
	if op := ops.OpOf(o); op.Reason != ops.ReasonSucceeded || op.Stale != "" || !op.ControllerMade {
		t.Fatalf("OpOf = %+v", op)
	}
	o.Status.Conditions[1].Status, o.Status.Conditions[1].Reason = metav1.ConditionTrue, ops.ReasonMaterialsChanged
	if op := ops.OpOf(o); op.Stale != ops.ReasonMaterialsChanged {
		t.Fatalf("a True Stale condition: %+v", op)
	}
}

// An Operation the controller created expires once history has passed since it finished. One that a
// user created never expires.
func TestExpired(t *testing.T) {
	finished := metav1.NewTime(at.Add(-time.Hour))
	o := opOf("w3-remove", 0, v1.OperationSucceeded, ops.ReasonSucceeded)
	o.Status.Finished = &finished
	if gone, _ := ops.Expired(o, 2*time.Hour, at); gone {
		t.Fatal("an operator's Operation expired")
	}
	o.ControllerMade = true
	if gone, after := ops.Expired(o, 2*time.Hour, at); gone || after != time.Hour {
		t.Fatalf("within the history: %t, %s", gone, after)
	}
	if gone, _ := ops.Expired(o, 30*time.Minute, at); !gone {
		t.Fatal("past the history: not expired")
	}
}
