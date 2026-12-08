package runs_test

import (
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
			if tc.action == runs.Start && len(d.Job.All) != len(tc.s.Members) {
				t.Errorf("All = %q, want every member", d.Job.All)
			}
		})
	}
}

// A job that runs is stopped when its fleet or cluster is paused or its target changed, and left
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
// RetryAfter; it waits for the trial an unfinished run of another target left open to end; it
// never resumes or replaces an unfinished run chalkctl left until the operator marks it abandoned;
// and a delivery whose trial rolled back is not tried again for the same target.
func TestDecideAfterARun(t *testing.T) {
	drift := current("n1")
	drift.DesiredConfig = "v2"
	run := func(state engine.RunState, executor string, updated time.Time) *engine.Record {
		return &engine.Record{ID: "c-20261208-3", Kind: engine.KindDeliver, Executor: executor, State: state, Updated: updated}
	}
	degraded := run(engine.Paused, "controller/c-0", now.Add(-time.Minute))
	degraded.Reason = engine.PausedDegraded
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
		action    runs.Action
		reason    string
		resume    bool
		after     time.Duration
	}{
		{name: "stopped", last: run(engine.Stopped, "controller/c-0", now), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "running when the controller died", last: run(engine.Running, "controller/c-1", now), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "failed just now", last: run(engine.Failed, "controller/c-0", now.Add(-time.Minute)), action: runs.Wait, reason: runs.ReasonRetryWait, after: 4 * time.Minute},
		{name: "failed a while ago", last: run(engine.Failed, "controller/c-0", now.Add(-10*time.Minute)), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "paused on a degraded cluster", last: degraded, action: runs.Wait, reason: runs.ReasonDegraded, after: 4 * time.Minute},
		{name: "chalkctl's", last: run(engine.Stopped, "chalkctl/alice@x1", now), action: runs.Nothing, reason: runs.ReasonForeignRun},
		{name: "chalkctl's, of another target", last: run(engine.Failed, "chalkctl/alice@x1", now), target: "sha256:older", action: runs.Nothing, reason: runs.ReasonForeignRun},
		{name: "chalkctl's, abandoned", last: run(engine.Stopped, "chalkctl/alice@x1", now), abandoned: "c-20261208-3", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "chalkctl's, another one abandoned", last: run(engine.Stopped, "chalkctl/alice@x1", now), abandoned: "c-20261207-2", action: runs.Nothing, reason: runs.ReasonForeignRun},
		{name: "chalkctl's that succeeded", last: run(engine.Succeeded, "chalkctl/alice@x1", now), action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "another target", last: run(engine.Stopped, "controller/c-0", now), target: "sha256:older", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "another target, on trial", last: onTrial(now.Add(3 * time.Minute)), target: "sha256:older", action: runs.Wait, reason: runs.ReasonTrialWait, after: 3 * time.Minute},
		{name: "another target, its trial over", last: onTrial(now.Add(-time.Second)), target: "sha256:older", action: runs.Start, reason: runs.ReasonConfigDrift},
		{name: "the same target, on trial", last: onTrial(now.Add(3 * time.Minute)), action: runs.Start, reason: runs.ReasonResume, resume: true},
		{name: "rolled back", last: run(engine.RolledBack, "controller/c-0", now), action: runs.Nothing, reason: runs.ReasonRolledBack},
		{name: "succeeded", last: run(engine.Succeeded, "controller/c-0", now), action: runs.Start, reason: runs.ReasonConfigDrift},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := state(drift)
			s.Last, s.LastTarget, s.Abandoned = tc.last, s.Target, tc.abandoned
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
