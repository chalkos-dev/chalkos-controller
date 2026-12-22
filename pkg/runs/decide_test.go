package runs_test

import (
	"cmp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

var (
	img1 = strings.Repeat("ab", 32)
	img2 = strings.Repeat("cd", 32)
	now  = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
)

// current is a reached, unlocked member that runs its desired image and config.
func current(name string) runs.Member {
	return runs.Member{Name: name, Reached: true, Config: "v1", DesiredConfig: "v1", Image: img1, DesiredImage: img1}
}

func state(members ...runs.Member) runs.State {
	return runs.State{Members: members, Target: runs.TargetOf(members), Now: now, RetryAfter: 5 * time.Minute}
}

func TestDecide(t *testing.T) {
	configDrift := current("n2")
	configDrift.DesiredConfig = "v2"
	imageDrift := current("n3")
	imageDrift.DesiredImage = img2
	locked := current("n4")
	locked.Locked, locked.DesiredConfig = true, "v2"
	unreached := current("n5")
	unreached.Reached, unreached.DesiredConfig = false, "v2"

	for _, tc := range []struct {
		name   string
		s      runs.State
		action runs.Action
		reason string
		kind   engine.Kind
		nodes  []string
	}{
		{name: "up to date", s: state(current("n1")), action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "config drift delivers to every unlocked reached node", s: state(current("n1"), configDrift, locked, unreached),
			action: runs.Start, reason: runs.ReasonConfigDrift, kind: engine.KindDeliver, nodes: []string{"n1", "n2"}},
		{name: "an image drift goes first", s: state(current("n1"), configDrift, imageDrift),
			action: runs.Start, reason: runs.ReasonImageDrift, kind: engine.KindUpgrade, nodes: []string{"n1", "n2", "n3"}},
		{name: "a locked node's drift starts nothing", s: state(current("n1"), locked), action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "an unreached node's drift starts nothing", s: state(current("n1"), unreached), action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "bring-up alone", s: func() runs.State { s := state(current("n1")); s.BringUp = true; return s }(),
			action: runs.Start, reason: runs.ReasonBringUp, kind: "", nodes: []string{"n1"}},
		{name: "paused", s: func() runs.State { s := state(configDrift); s.Paused = true; return s }(), action: runs.Nothing, reason: runs.ReasonPaused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := runs.Decide(tc.s)
			if d.Action != tc.action || d.Reason != tc.reason || d.Job.Kind != tc.kind {
				t.Fatalf("Decide = %+v", d)
			}
			if tc.action == runs.Start && (!slices.Equal(d.Job.Nodes, tc.nodes) || d.Job.Target != tc.s.Target) {
				t.Errorf("job = %+v", d.Job)
			}
			var all []string
			for _, m := range tc.s.Members {
				all = append(all, m.Name)
			}
			if slices.Sort(all); tc.action == runs.Start && !slices.Equal(d.Job.All, all) {
				t.Errorf("All = %q, want every member, %q", d.Job.All, all)
			}
		})
	}
}

// A bring-up's job awaits the unreported replacements among the nodes it reaches.
func TestDecideAwaitsUnreportedNodes(t *testing.T) {
	surge, far := current("n2"), current("n3")
	surge.Unreported = true
	far.Unreported, far.Reached = true, false
	s := state(current("n1"), surge, far)
	s.BringUp = true
	d := runs.Decide(s)
	if d.Action != runs.Start || d.Reason != runs.ReasonBringUp || !slices.Equal(d.Job.Await, []string{"n2"}) {
		t.Errorf("Decide = %+v", d)
	}
}

// A job that runs is stopped when its cluster is paused or its target changed, and left
// alone otherwise.
func TestDecideWithAJobRunning(t *testing.T) {
	s := state(current("n1"))
	s.Active = &runs.Job{Target: s.Target}
	if d := runs.Decide(s); d.Action != runs.Nothing || d.Reason != runs.ReasonRunning {
		t.Errorf("running: %+v", d)
	}
	s.Paused = true
	if d := runs.Decide(s); d.Action != runs.Stop || d.Reason != runs.ReasonPaused {
		t.Errorf("paused: %+v", d)
	}
	s.Paused, s.Active.Target = false, "sha256:older"
	if d := runs.Decide(s); d.Action != runs.Stop || d.Reason != runs.ReasonSpecChanged {
		t.Errorf("spec changed: %+v", d)
	}
}

// The controller resumes its own unfinished run of the same target, a failed or paused one after
// RetryAfter, unless every node it reaches was read running its desired image and config since
// the run ended and no trial of the run is open; it waits for the trial an unfinished run of
// another target left open to end; it never resumes or replaces an unfinished run chalkctl left
// until the operator marks it abandoned;
// a delivery whose trial rolled back is not tried again for the same target; a run that succeeded
// starts no other until its nodes were read again; and a run that failed to start waits
// RetryAfter before it is tried again.
func TestDecideAfterARun(t *testing.T) {
	run := func(state engine.RunState, executor string, updated time.Time) *engine.Record {
		return &engine.Record{ID: "c-20261208-3", Kind: engine.KindDeliver, Executor: executor, State: state, Updated: updated,
			Policies: map[string]engine.PolicySelection{"": {Source: "running"}}}
	}
	// older is a run as a controller recorded it that knew no policies.
	older := func(state engine.RunState, node engine.NodeRecord) *engine.Record {
		r := run(state, "controller/c-0", now.Add(-time.Minute))
		r.Policies, r.Plan = nil, []engine.Stage{{Stage: "deliver", Nodes: map[string]*engine.NodeRecord{"n1": &node}}}
		return r
	}
	paused := func(reason string) *engine.Record {
		r := run(engine.Paused, "controller/c-0", now.Add(-time.Minute))
		r.Reason = reason
		return r
	}
	unnamed := func(fenceExecutor string) *engine.Record {
		r := run(engine.Stopped, "", now)
		r.Fence = engine.RecordFence{Cluster: "c", Generation: 4, Executor: fenceExecutor}
		return r
	}
	unhealthy := "c: cluster health Degraded (etcd: 2/3 members)"
	onTrial := func(deadline time.Time) *engine.Record {
		r := run(engine.Stopped, "controller/c-0", now.Add(-time.Minute))
		r.Plan = []engine.Stage{{Stage: "deliver", Nodes: map[string]*engine.NodeRecord{
			"n1": {State: engine.Trial, Trial: &engine.TrialRecord{Version: "v2", Previous: "v1", Deadline: deadline}},
			"n2": {State: engine.Done},
		}}}
		return r
	}
	for _, tc := range []struct {
		name      string
		last      *engine.Record
		target    string
		abandoned string
		// attempt is the last attempt that failed to start a run; observed when the node was read.
		attempt  *runs.Attempt
		observed time.Time
		// converged has the node run its desired config, as after the operator delivered it with
		// chalkctl; bringUp leaves the cluster to bring up; neverRead has the controller not read
		// the node at all, as a Machine replaced under its name.
		converged, bringUp, neverRead bool
		action                        runs.Action
		reason                        string
		resume                        bool
		after                         time.Duration
		msg                           string
	}{
		{name: "stopped", last: run(engine.Stopped, "controller/c-0", now), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "running when the controller died", last: run(engine.Running, "controller/c-1", now), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "failed just now", last: run(engine.Failed, "controller/c-0", now.Add(-time.Minute)), action: runs.Wait, reason: runs.ReasonRetryWait, after: 4 * time.Minute,
			msg: "the controller resumes it at " + now.Add(4*time.Minute).UTC().Format(time.RFC3339)},
		{name: "failed a while ago", last: run(engine.Failed, "controller/c-0", now.Add(-10*time.Minute)), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "paused on a degraded cluster", last: paused(engine.PausedDegraded), action: runs.Wait, reason: runs.ReasonDegraded, after: 4 * time.Minute},
		{name: "paused on a gate's timeout", last: paused(engine.PausedGateTimeout), action: runs.Wait, reason: runs.ReasonRetryWait, after: 4 * time.Minute},
		{name: "fenced out just now", last: run(engine.FencedOut, "controller/c-0", now.Add(-time.Minute)), action: runs.Wait, reason: runs.ReasonRetryWait, after: 4 * time.Minute},
		{name: "fenced out a while ago", last: run(engine.FencedOut, "controller/c-0", now.Add(-10*time.Minute)), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "chalkctl's, running", last: run(engine.Running, "chalkctl/alice@x1", now), action: runs.Nothing, reason: runs.ReasonForeignRun},
		{name: "unnamed, the fence the controller's", last: unnamed("controller/c-0"), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "unnamed, the fence chalkctl's", last: unnamed("chalkctl/alice@x1"), action: runs.Nothing, reason: runs.ReasonForeignRun, msg: "of chalkctl/alice@x1 is unfinished"},
		{name: "unnamed", last: unnamed(""), action: runs.Nothing, reason: runs.ReasonForeignRun, msg: "of an unnamed executor is unfinished"},
		{name: "chalkctl's", last: run(engine.Stopped, "chalkctl/alice@x1", now), action: runs.Nothing, reason: runs.ReasonForeignRun},
		{name: "chalkctl's, of another target", last: run(engine.Failed, "chalkctl/alice@x1", now), target: "sha256:older", action: runs.Nothing, reason: runs.ReasonForeignRun},
		{name: "chalkctl's, abandoned", last: run(engine.Stopped, "chalkctl/alice@x1", now), abandoned: "c-20261208-3", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "chalkctl's, another one abandoned", last: run(engine.Stopped, "chalkctl/alice@x1", now), abandoned: "c-20261207-2", action: runs.Nothing, reason: runs.ReasonForeignRun},
		{name: "chalkctl's that succeeded", last: run(engine.Succeeded, "chalkctl/alice@x1", now.Add(-time.Minute)), action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "another target", last: run(engine.Stopped, "controller/c-0", now), target: "sha256:older", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "another target, on trial", last: onTrial(now.Add(3 * time.Minute)), target: "sha256:older", action: runs.Wait, reason: runs.ReasonTrialWait, after: 3 * time.Minute},
		{name: "another target, its trial over", last: onTrial(now.Add(-time.Second)), target: "sha256:older", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "the same target, on trial", last: onTrial(now.Add(3 * time.Minute)), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "stopped, the nodes converged", last: run(engine.Stopped, "controller/c-0", now.Add(-time.Minute)), converged: true,
			action: runs.Nothing, reason: runs.ReasonUpToDate, msg: "run c-20261208-3 is unfinished (Stopped)"},
		{name: "running when the controller died, the nodes converged", last: run(engine.Running, "controller/c-1", now.Add(-time.Minute)), converged: true,
			action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "failed just now, the nodes converged", last: run(engine.Failed, "controller/c-0", now.Add(-time.Minute)), converged: true,
			action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "paused on a degraded cluster, the nodes converged", last: paused(engine.PausedDegraded), converged: true, action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "fenced out just now, the nodes converged", last: run(engine.FencedOut, "controller/c-0", now.Add(-time.Minute)), converged: true,
			action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "stopped, the nodes converged but not read since", last: run(engine.Stopped, "controller/c-0", now.Add(-time.Minute)), converged: true,
			observed: now.Add(-2 * time.Minute), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "stopped, the nodes converged but never read", last: run(engine.Stopped, "controller/c-0", now.Add(-time.Minute)), converged: true,
			neverRead: true, action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "stopped, the nodes converged and the cluster to bring up", last: run(engine.Stopped, "controller/c-0", now.Add(-time.Minute)), converged: true,
			bringUp: true, action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "the same target, on trial, the nodes converged", last: onTrial(now.Add(3 * time.Minute)), converged: true,
			action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "the same target, its trial over, the nodes converged", last: onTrial(now.Add(-time.Second)), converged: true,
			action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "chalkctl's, the nodes converged", last: run(engine.Stopped, "chalkctl/alice@x1", now.Add(-time.Minute)), converged: true,
			action: runs.Nothing, reason: runs.ReasonForeignRun},
		{name: "another target after the nodes converged under the stopped run", last: run(engine.Stopped, "controller/c-0", now.Add(-time.Minute)),
			target: "sha256:older", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "older, stopped", last: older(engine.Stopped, engine.NodeRecord{State: engine.Pending}), action: runs.Nothing, reason: runs.ReasonNotResumable,
			msg: "without its orchestration policy; the controller starts no run until it is marked abandoned"},
		{name: "older, failed, a node held", last: older(engine.Failed, engine.NodeRecord{Held: true}), action: runs.Nothing, reason: runs.ReasonNotResumable,
			msg: "it may still hold n1, which to release first"},
		{name: "older, abandoned", last: older(engine.Stopped, engine.NodeRecord{State: engine.Pending}), abandoned: "c-20261208-3", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "older, of another target", last: older(engine.Stopped, engine.NodeRecord{State: engine.Pending}), target: "sha256:older", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "older, the nodes converged", last: older(engine.Stopped, engine.NodeRecord{State: engine.Done}), converged: true, action: runs.Nothing, reason: runs.ReasonUpToDate},
		{name: "older, succeeded", last: older(engine.Succeeded, engine.NodeRecord{State: engine.Done}), action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "rolled back", last: run(engine.RolledBack, "controller/c-0", now), action: runs.Nothing, reason: runs.ReasonRolledBack},
		{name: "succeeded", last: run(engine.Succeeded, "controller/c-0", now.Add(-time.Minute)), action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "succeeded, the node not read since", last: run(engine.Succeeded, "controller/c-0", now.Add(-time.Minute)), observed: now.Add(-2 * time.Minute),
			action: runs.Nothing, reason: runs.ReasonUpToDate, msg: "run c-20261208-3 succeeded"},
		{name: "succeeded for another target, the node not read since", last: run(engine.Succeeded, "controller/c-0", now.Add(-time.Minute)), target: "sha256:older",
			observed: now.Add(-2 * time.Minute), action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "failed to start on a degraded cluster", attempt: &runs.Attempt{At: now.Add(-time.Minute), Err: unhealthy, Degraded: true},
			action: runs.Wait, reason: runs.ReasonDegraded, after: 4 * time.Minute, msg: unhealthy},
		{name: "failed to start on a degraded cluster a while ago", attempt: &runs.Attempt{At: now.Add(-10 * time.Minute), Err: unhealthy, Degraded: true},
			action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "failed to start", attempt: &runs.Attempt{At: now.Add(-time.Minute), Err: "reading the registry: connection refused"},
			action: runs.Wait, reason: runs.ReasonRetryWait, after: 4 * time.Minute,
			msg: "reading the registry: connection refused; the controller tries again at " + now.Add(4*time.Minute).UTC().Format(time.RFC3339) + ", or once the Cluster's spec changes"},
		{name: "failed to start a while ago", attempt: &runs.Attempt{At: now.Add(-10 * time.Minute), Err: "reading the registry: connection refused"},
			action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "failed to start, the spec changed since", attempt: &runs.Attempt{At: now.Add(-time.Minute), Err: "no other router carries the routes", Generation: 1},
			action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "failed to resume", last: run(engine.Stopped, "controller/c-0", now.Add(-2*time.Minute)), attempt: &runs.Attempt{At: now.Add(-time.Minute), Err: "n2 not reached"},
			action: runs.Wait, reason: runs.ReasonRetryWait, after: 4 * time.Minute, msg: "n2 not reached"},
		{name: "failed to start before the last run", last: run(engine.Stopped, "controller/c-0", now.Add(-time.Minute)), attempt: &runs.Attempt{At: now.Add(-2 * time.Minute), Err: "n2 not reached"},
			action: runs.Start, reason: runs.ReasonResume, resume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drift := current("n1")
			drift.DesiredConfig, drift.Observed = "v2", cmp.Or(tc.observed, now)
			if tc.neverRead {
				drift.Observed = time.Time{}
			}
			if tc.converged {
				drift.Config = "v2"
			}
			s := state(drift)
			s.Last, s.LastTarget, s.Abandoned, s.Attempt, s.BringUp = tc.last, s.Target, tc.abandoned, tc.attempt, tc.bringUp
			if tc.target != "" {
				s.LastTarget = tc.target
			}
			d := runs.Decide(s)
			if d.Action != tc.action || d.Reason != tc.reason || (d.Job.Resume != nil) != tc.resume {
				t.Fatalf("Decide = %+v", d)
			}
			if d.After != tc.after {
				t.Errorf("wait %v, want %v", d.After, tc.after)
			}
			if tc.resume && d.Job.Kind != engine.KindDeliver {
				t.Errorf("a resume runs the record's kind, not %q", d.Job.Kind)
			}
			if !strings.Contains(d.Message, tc.msg) {
				t.Errorf("message %q, want %q in it", d.Message, tc.msg)
			}
			if d.Reason == runs.ReasonForeignRun && (!strings.Contains(d.Message, tc.last.ID) || !strings.Contains(d.Message, tc.last.Executor)) {
				t.Errorf("message %q names neither the run nor its executor", d.Message)
			}
		})
	}
}

// The target changes with a node's desired image, desired config or lock, and not with what the
// node runs.
func TestTargetOf(t *testing.T) {
	a := []runs.Member{current("n1"), current("n2")}
	b := []runs.Member{current("n2"), current("n1")}
	if runs.TargetOf(a) != runs.TargetOf(b) {
		t.Error("the target depends on the members' order")
	}
	b[0].Config = "v0"
	if runs.TargetOf(a) != runs.TargetOf(b) {
		t.Error("the target depends on what a node runs")
	}
	for _, change := range []func(*runs.Member){
		func(m *runs.Member) { m.DesiredConfig = "v2" },
		func(m *runs.Member) { m.DesiredImage = img2 },
		func(m *runs.Member) { m.Locked = true },
	} {
		c := []runs.Member{current("n1"), current("n2")}
		change(&c[1])
		if runs.TargetOf(a) == runs.TargetOf(c) {
			t.Errorf("the target misses a change: %+v", c[1])
		}
	}
	if !strings.HasPrefix(runs.TargetOf(a), "sha256:") {
		t.Errorf("target %q", runs.TargetOf(a))
	}
}

// A queued Operation goes first: a run that goes on stops at its next safe point, and none
// starts, on a paused cluster too.
func TestAQueuedOperationGoesFirst(t *testing.T) {
	m := runs.Member{Name: "n1", Reached: true, Config: "a", DesiredConfig: "b", Image: img1, DesiredImage: img1, Observed: now}
	s := runs.State{Members: []runs.Member{m}, Now: now, Queued: "cp2-disk-replaced"}
	s.Target = runs.TargetOf(s.Members)
	for _, paused := range []bool{false, true} {
		s.Paused, s.Active = paused, nil
		if d := runs.Decide(s); d.Action != runs.Nothing || d.Reason != runs.ReasonOperationQueued || !strings.Contains(d.Message, "cp2-disk-replaced") {
			t.Fatalf("idle, paused %t: %+v", paused, d)
		}
		s.Active = &runs.Job{Kind: engine.KindDeliver, Target: s.Target}
		if d := runs.Decide(s); d.Action != runs.Stop || d.Reason != runs.ReasonOperationQueued {
			t.Fatalf("running, paused %t: %+v", paused, d)
		}
	}
}

// With nothing to deliver, a cluster renews the due certificates of the nodes it reaches, once
// each was read after the last renewal, and runs its pending revocations at most once per
// RetryAfter; a paused cluster does neither.
func TestMaintenanceJobs(t *testing.T) {
	m := func(name string, renewAt time.Time) runs.Member {
		c := current(name)
		c.Observed, c.RenewAt = now, renewAt
		return c
	}
	s := state(m("n1", now.Add(-time.Hour)), m("n2", now.Add(time.Hour)), m("n3", time.Time{}))
	s.Renews, s.RetryAfter = true, time.Minute
	if d := runs.Decide(s); d.Action != runs.Start || d.Job.Kind != runs.KindRenew || !slices.Equal(d.Job.Nodes, []string{"n1"}) ||
		!slices.Equal(d.Job.All, []string{"n1", "n2", "n3"}) || d.Reason != runs.ReasonCertificatesDue {
		t.Fatalf("due: %+v", d)
	}
	s.Renews = false
	if d := runs.Decide(s); d.Action != runs.Nothing {
		t.Fatalf("the flavor renews: %+v", d)
	}
	s.Renews = true
	s.Maintained = map[engine.Kind]time.Time{runs.KindRenew: now.Add(time.Second)}
	if d := runs.Decide(s); d.Action != runs.Nothing {
		t.Fatalf("read before the renewal ended: %+v", d)
	}
	s.Maintained, s.Pending = nil, []string{"w7"}
	if d := runs.Decide(s); d.Action != runs.Start || d.Job.Kind != runs.KindRevocations || d.Reason != runs.ReasonPendingRevocations {
		t.Fatalf("pending: %+v", d)
	}
	s.Maintained = map[engine.Kind]time.Time{runs.KindRevocations: now.Add(-30 * time.Second)}
	if d := runs.Decide(s); d.Job.Kind != runs.KindRenew {
		t.Fatalf("pending again within RetryAfter: %+v", d)
	}
	s.Paused = true
	if d := runs.Decide(s); d.Action != runs.Nothing {
		t.Fatalf("paused: %+v", d)
	}
}

// A drift goes before maintenance.
func TestMaintenanceAfterDrift(t *testing.T) {
	n1 := current("n1")
	n1.Config, n1.RenewAt = "v0", now.Add(-time.Hour)
	s := state(n1)
	s.Renews, s.Pending = true, []string{"w7"}
	if d := runs.Decide(s); d.Job.Kind != engine.KindDeliver {
		t.Fatalf("drift: %+v", d)
	}
}
