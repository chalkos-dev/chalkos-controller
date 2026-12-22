package ops_test

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

func rotateOp(name string, age int, target string) ops.Op {
	return ops.Op{Name: name, UID: "uid-" + name, Created: at.Add(time.Duration(age) * time.Minute),
		Spec: v1.OperationSpec{ClusterRef: prod, Rotate: &v1.RotateOperation{Target: target}}}
}

func begun(o ops.Op, phase string) ops.Op {
	t := metav1.NewTime(at.Add(-time.Minute))
	o.Status.Phase = v1.OperationRunning
	o.Status.Rotation = &v1.OperationRotation{Target: ops.Target(o.Spec), Begun: &t, Phase: phase}
	return o
}

// atGuards returns o paused at the guards in the applied refresh phase. The guards were asked
// shortly before at.
func atGuards(o ops.Op, guards ...v1.RotationGuard) ops.Op {
	o = begun(o, "refresh")
	asked := metav1.NewTime(at.Add(-10 * time.Second))
	o.Status.Phase, o.Reason = v1.OperationPaused, ops.ReasonGuard
	o.Status.Rotation.Applied, o.Status.Rotation.Guards, o.Status.Rotation.Asked = true, guards, &asked
	return o
}

func TestDecide(t *testing.T) {
	recorded := &ops.Recorded{Target: "prod/ca", Phase: "accept", Begun: at.Add(-time.Minute)}
	failed := rotateOp("r", 0, "ca")
	failed.Status.Phase = v1.OperationPaused
	failed.Status.Retry = &v1.OperationRetry{At: metav1.NewTime(at.Add(-time.Minute)), Error: "n2 does not answer"}
	older := opOf("older", -60, v1.OperationPending, ops.ReasonQueued)
	olderCA := rotateOp("older-ca", -60, "ca")
	olderCA.Status.Phase, olderCA.Reason = v1.OperationPaused, ops.ReasonRetryWait
	for _, c := range []struct {
		name    string
		s       ops.State
		action  ops.Action
		phase   v1.OperationPhase
		reason  string
		message string
		begin   bool
	}{
		{"new rotation", ops.State{Op: rotateOp("r", 0, "ca")}, ops.Start, v1.OperationPending, ops.ReasonQueued, "waiting for the Lease of prod", true},
		{"its own recorded rotation goes on", ops.State{Op: begun(rotateOp("r", 0, "ca"), "accept"), Recorded: recorded}, ops.Start, v1.OperationPending, ops.ReasonQueued, "", false},
		{"a crash after the begin", ops.State{Op: rotateOp("r", 0, "ca"), Recorded: recorded}, ops.Start, v1.OperationPending, ops.ReasonQueued, "", false},
		{"another target runs", ops.State{Op: rotateOp("r", 0, "ca"), Recorded: &ops.Recorded{Target: "prod/kubernetes-ca", Phase: "switch"}}, ops.Nothing, v1.OperationPending, ops.ReasonRotationRuns, "rotation prod/kubernetes-ca", false},
		{"an older Operation rotates it", ops.State{Op: rotateOp("r", 0, "ca"), Recorded: recorded, Others: []ops.Op{olderCA}}, ops.Nothing, v1.OperationPending, ops.ReasonRotationRuns, "Operation older-ca", false},
		{"ended outside", ops.State{Op: begun(rotateOp("r", 0, "ca"), "refresh")}, ops.End, v1.OperationSucceeded, ops.ReasonEnded, "records no rotation of prod/ca", false},
		{"ended, another target runs", ops.State{Op: begun(rotateOp("r", 0, "ca"), "refresh"), Recorded: &ops.Recorded{Target: "prod/node-issuer", Phase: "accept"}}, ops.End, v1.OperationSucceeded, ops.ReasonEnded, "records no rotation of prod/ca", false},
		{"waits to retry", ops.State{Op: failed, RetryAfter: 5 * time.Minute}, ops.Wait, v1.OperationPaused, ops.ReasonRetryWait, "n2 does not answer", false},
		{"retries", ops.State{Op: failed, RetryAfter: time.Second}, ops.Start, v1.OperationPending, ops.ReasonQueued, "", true},
		{"an older Operation goes first", ops.State{Op: rotateOp("r", 0, "ca"), Others: []ops.Op{older}}, ops.Nothing, v1.OperationPending, ops.ReasonQueued, "Operation older goes first", false},
		{"a younger Operation waits", ops.State{Op: opOf("r", 0, "", ""), Others: []ops.Op{opOf("younger", 1, v1.OperationPending, ops.ReasonQueued)}}, ops.Start, v1.OperationPending, ops.ReasonQueued, "", false},
		{"running", ops.State{Op: begun(rotateOp("r", 0, "ca"), "accept"), Active: true}, ops.Nothing, v1.OperationRunning, ops.ReasonRunning, "", false},
		{"ended", ops.State{Op: opOf("r", 0, v1.OperationFailed, ops.ReasonFailed)}, ops.Nothing, v1.OperationFailed, ops.ReasonFailed, "", false},
		{"paused, new", ops.State{Op: rotateOp("r", 0, "ca"), Paused: true}, ops.Nothing, v1.OperationPending, ops.ReasonClusterPaused, "the cluster prod is paused", false},
		{"paused, at its guards", ops.State{Op: atGuards(rotateOp("r", 0, "ca")), Recorded: recorded, Paused: true}, ops.Nothing, v1.OperationPaused, ops.ReasonClusterPaused, "unpause it", false},
		{"paused, waits to retry", ops.State{Op: failed, RetryAfter: time.Second, Paused: true}, ops.Nothing, v1.OperationPaused, ops.ReasonClusterPaused, "", false},
		{"paused, running goes on", ops.State{Op: begun(rotateOp("r", 0, "ca"), "accept"), Active: true, Paused: true}, ops.Nothing, v1.OperationRunning, ops.ReasonRunning, "", false},
		{"paused, ended", ops.State{Op: opOf("r", 0, v1.OperationFailed, ops.ReasonFailed), Paused: true}, ops.Nothing, v1.OperationFailed, ops.ReasonFailed, "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.s.Now = at
			d := ops.Decide(c.s)
			if d.Action != c.action || d.Phase != c.phase || d.Reason != c.reason || !strings.Contains(d.Message, c.message) || d.Begin != c.begin {
				t.Fatalf("Decide = %+v", d)
			}
		})
	}
}

// A rotation at its guards waits until the earliest Until of a Time guard, or GuardRequeue after
// other guards were last asked. finishNow skips the overridable guards at once. An Outputs guard
// also passes once all its outputs have been refreshed.
func TestDecideGuards(t *testing.T) {
	until := metav1.NewTime(at.Add(time.Hour))
	clientCerts := v1.RotationGuard{Kind: v1.GuardTime, Name: "clientCertificates", Reason: "old client certificates", Until: &until, Overridable: true}
	pods := v1.RotationGuard{Kind: v1.GuardHook, Name: "podsTrustCA", Reason: "1 pod", Answer: "DENIED needs-restart", Overridable: true}
	encrypted := v1.RotationGuard{Kind: v1.GuardHook, Name: "encryptedCurrent", Reason: "3 objects", Answer: "RETRY"}
	outputs := v1.RotationGuard{Kind: v1.GuardOutputs, Name: "outputs", Reason: "1 output", Overridable: true, Outputs: []string{"Operation site/alice-kubeconfig"}}
	rec := &ops.Recorded{Target: "prod/cas", Phase: "refresh"}
	decide := func(o ops.Op, outputsCurrent bool) ops.Decision {
		return ops.Decide(ops.State{Op: o, Recorded: rec, Now: at, OutputsCurrent: outputsCurrent})
	}
	if d := decide(atGuards(rotateOp("r", 0, "cas"), clientCerts), false); d.Action != ops.Wait || d.After != time.Hour || d.Reason != ops.ReasonGuard ||
		!strings.Contains(d.Message, "set spec.rotate.finishNow to finish now") {
		t.Fatalf("a Time guard: %+v", d)
	}
	if d := decide(atGuards(rotateOp("r", 0, "cas"), clientCerts, pods), false); d.Action != ops.Wait || d.After != 50*time.Second {
		t.Fatalf("a hook guard asked 10s ago: %+v", d)
	}
	overdue := pods
	overdue.Overdue = true
	if d := decide(atGuards(rotateOp("r", 0, "cas"), overdue), false); d.Reason != ops.ReasonGuardOverdue || !strings.Contains(d.Message, "podsTrustCA has held longer than its flavor expects") {
		t.Fatalf("an overdue guard: %+v", d)
	}
	if d := decide(atGuards(rotateOp("r", 0, "cas"), outputs), false); d.Action != ops.Wait {
		t.Fatalf("outputs not refreshed: %+v", d)
	}
	if d := decide(atGuards(rotateOp("r", 0, "cas"), outputs), true); d.Action != ops.Start || d.Begin {
		t.Fatalf("outputs refreshed since: %+v", d)
	}
	now := atGuards(rotateOp("r", 0, "cas"), clientCerts, pods, outputs)
	now.Spec.Rotate.FinishNow = true
	if d := decide(now, false); d.Action != ops.Start {
		t.Fatalf("finishNow: %+v", d)
	}
	now.Status.Rotation.Guards = append(now.Status.Rotation.Guards, encrypted)
	if d := decide(now, false); d.Action != ops.Wait || !strings.Contains(d.Message, "encryptedCurrent") || strings.Contains(d.Message, "finishNow") {
		t.Fatalf("finishNow at a guard it cannot pass: %+v", d)
	}
}

// A succeeded run Operation with stale outputs is refreshed once no older Operation wants the
// Lease. After a failed refresh it waits first. A refresh interrupted by a restart starts again. An
// Operation that cannot be refreshed is never tried.
func TestDecideRefresh(t *testing.T) {
	stale := func(reason string) ops.Op { return staleRun("alice-kubeconfig", -600, reason) }
	failed := stale(ops.ReasonRefreshFailed)
	failed.Status.Retry = &v1.OperationRetry{At: metav1.NewTime(at.Add(-time.Minute)), Error: "dial w1: refused"}
	for _, c := range []struct {
		name   string
		s      ops.State
		action ops.Action
		stale  string
	}{
		{"current", ops.State{Op: stale("")}, ops.Nothing, ""},
		{"stale", ops.State{Op: stale(ops.ReasonMaterialsChanged)}, ops.Refresh, ops.ReasonMaterialsChanged},
		{"an older Operation goes first", ops.State{Op: stale(ops.ReasonMaterialsChanged), Others: []ops.Op{opOf("older", -700, v1.OperationPending, ops.ReasonQueued)}}, ops.Nothing, ops.ReasonMaterialsChanged},
		{"refreshing", ops.State{Op: stale(ops.ReasonRefreshing), Active: true}, ops.Nothing, ""},
		{"refreshing, cut short", ops.State{Op: stale(ops.ReasonRefreshing)}, ops.Refresh, ops.ReasonMaterialsChanged},
		{"failed, waits", ops.State{Op: failed, RetryAfter: 5 * time.Minute}, ops.Wait, ""},
		{"failed, tries again", ops.State{Op: failed, RetryAfter: time.Second}, ops.Refresh, ops.ReasonMaterialsChanged},
		{"cannot be refreshed", ops.State{Op: stale(ops.ReasonNotRefreshable)}, ops.Nothing, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.s.Now = at
			d := ops.Decide(c.s)
			if d.Action != c.action || d.Phase != v1.OperationSucceeded || d.Stale != c.stale {
				t.Fatalf("Decide = %+v", d)
			}
		})
	}
}

// A run Operation with stale outputs is not refreshed while its cluster is paused.
func TestNoRefreshWhilePaused(t *testing.T) {
	for _, reason := range []string{ops.ReasonMaterialsChanged, ops.ReasonRefreshing} {
		d := ops.Decide(ops.State{Op: staleRun("alice-kubeconfig", -600, reason), Now: at, Paused: true})
		if d.Action != ops.Nothing || d.Phase != v1.OperationSucceeded || d.Stale != ops.ReasonMaterialsChanged || !strings.Contains(d.StaleMessage, "paused") {
			t.Fatalf("Decide of %s = %+v", reason, d)
		}
	}
}
