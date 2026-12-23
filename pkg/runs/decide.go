// The comments // --8<-- mark the section the docs include.

// Package runs delivers config to a cluster's installed nodes, upgrades them and brings the cluster
// up. It uses the chalkos SDK in the same way as chalkctl config apply and chalkctl upgrade. Decide
// says what to run and when. The package does not use Kubernetes objects.
package runs

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// ExecutorPrefix starts the executor name of every run the controller starts.
const ExecutorPrefix = "controller/"

// Member is the part of a cluster's node that Decide uses.
type Member struct {
	Name string
	// Locked excludes the node from runs.
	Locked bool
	// Reached is true if the controller's last read of the node succeeded.
	Reached bool
	// Config is the config version the node runs, and DesiredConfig the one it should run. Image
	// and DesiredImage are the same for the image's root hash. Empty means unknown.
	Config, DesiredConfig string
	Image, DesiredImage   string
	// Observed is when the controller last read the node's config and image, or zero if it never
	// did. A drift that was read before the last run ended may be outdated, so after a successful
	// run it does not start another one.
	Observed time.Time
	// RenewAt is when the node's certificate becomes due for renewal. Zero means unknown, and the
	// certificate is then never due.
	RenewAt time.Time
	// Unjoined is true if the node had no materials when the controller last read it. This is the
	// case for a node that was installed after the cluster's bootstrap and has not joined yet.
	Unjoined bool
	// Unreported is true for an installed replacement node that has materials but whose Joined
	// condition is not True yet. A bring-up waits until the node has joined and reports it.
	Unreported bool
}

// eligible reports whether a run may change the node.
func (m Member) eligible() bool { return m.Reached && !m.Locked }

func (m Member) imageDrift() bool {
	return m.Image != "" && m.DesiredImage != "" && m.Image != m.DesiredImage
}

func (m Member) configDrift() bool { return m.DesiredConfig != "" && m.Config != m.DesiredConfig }

// TargetOf returns a digest of each member's desired image, desired config and lock. A run is
// outdated if the cluster's target has changed since the run was planned.
func TargetOf(members []Member) string {
	lines := make([]string, 0, len(members))
	for _, m := range members {
		lines = append(lines, fmt.Sprintf("%s %s %s %t", m.Name, m.DesiredImage, m.DesiredConfig, m.Locked))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// Kinds of maintenance jobs. They change no image or config and save no run record.
const (
	// KindRenew renews the node certificates of Job.Nodes.
	KindRenew engine.Kind = "renew"
	// KindRevocations runs the cluster's pending revocations.
	KindRevocations engine.Kind = "revocations"
)

// Job is a run that the controller executes on a cluster's nodes.
type Job struct {
	// Kind is engine.KindUpgrade, engine.KindDeliver or the kind of a maintenance job. If it is
	// empty, the job only brings the cluster up.
	Kind engine.Kind
	// Nodes are the nodes the run changes, sorted by name: those that the controller reaches and
	// that are not locked. All is every node of the cluster. The run raises the fence on all of
	// them.
	Nodes, All []string
	// Target is the cluster's target when the job was planned.
	Target string
	// Resume is the unfinished run to resume, or nil to start a new one.
	Resume *engine.Record
	// Generation is the Cluster's metadata.generation when the job was decided.
	Generation int64
	// Await are the Unreported nodes in Nodes. The job's bring-up waits until they have joined.
	Await []string
}

// State is the input of Decide.
type State struct {
	// Paused is true if the Cluster is paused.
	Paused bool
	// Queued is the name of an Operation that has the cluster's Lease or waits for it, or "" if
	// there is none. Operations go before runs.
	Queued  string
	Members []Member
	// BringUp is true if the cluster's images declare a bootstrap and either the secrets store has
	// no record of it, or a node without materials still has to join.
	BringUp bool
	// Renews is true if the controller renews the cluster's node certificates, because the flavor
	// does not do it.
	Renews bool
	// Pending are the names whose revocation is still pending in the cluster's secrets store.
	Pending []string
	// Maintained is when the last maintenance job of each kind ended without an error.
	Maintained map[engine.Kind]time.Time
	// Target is the cluster's current target, from TargetOf.
	Target string
	// Last is the record of the cluster's last run. LastTarget is the target that run was planned
	// from.
	Last       *engine.Record
	LastTarget string
	// Abandoned is the ID of a run that the operator marked as abandoned. Decide ignores that run.
	Abandoned string
	// Active is the job that runs on the cluster now, or nil.
	Active *Job
	// Attempt is set if the controller's last start or resume of a run failed before the engine
	// saved a record.
	Attempt *Attempt
	// Generation is the Cluster's metadata.generation. It goes up when the spec changes.
	Generation int64
	// Now is the time of the decision. RetryAfter is how long to wait after a failed attempt, or
	// before a failed, paused or fenced run is resumed.
	Now        time.Time
	RetryAfter time.Duration
}

// Attempt is a start or resume of a run that failed before the engine saved a record. For example,
// the engine refused because of the cluster's health, a node of the resumed run could not be
// reached, or the plan could not read the registry.
//
// The caller sets it from the error of the last job it started. It no longer counts once a record
// was updated after At or the Cluster's spec has changed.
type Attempt struct {
	// At is when the job ended. Err is its error.
	At  time.Time
	Err string
	// Generation is the Cluster's metadata.generation when the job was decided.
	Generation int64
	// Degraded is true if the engine refused to start the run because the cluster's health was not
	// OK.
	Degraded bool
}

// Action is what the controller should do.
type Action string

const (
	// Nothing means there is nothing to do, for example because the cluster is up to date or
	// paused, or because a job is already running.
	Nothing Action = "Nothing"
	// Start starts the decision's Job.
	Start Action = "Start"
	// Stop asks the running job to stop at its next safe point.
	Stop Action = "Stop"
	// Wait decides again after the decision's After.
	Wait Action = "Wait"
)

// Reasons for decisions. They appear in the Cluster's Progressing condition.
const (
	ReasonUpToDate    = "UpToDate"
	ReasonPaused      = "Paused"
	ReasonRunning     = "Running"
	ReasonSpecChanged = "SpecChanged"
	ReasonBringUp     = "BringUp"
	ReasonConfigDrift = "ConfigDrift"
	ReasonImageDrift  = "ImageDrift"
	ReasonResume      = "Resume"
	ReasonRetryWait   = "RetryWait"
	ReasonRolledBack  = "RolledBack"
	ReasonForeignRun  = "ForeignRun"
	// ReasonNotResumable means an older controller left an unfinished run whose record has no
	// orchestration policy.
	ReasonNotResumable = "NotResumable"
	ReasonTrialWait    = "TrialWait"
	// ReasonDegraded means a run waits because the cluster's health is not OK.
	ReasonDegraded = "Degraded"
	// ReasonOperationQueued means a run waits for an Operation.
	ReasonOperationQueued = "OperationQueued"
	// ReasonPendingRevocations and ReasonCertificatesDue start maintenance jobs.
	ReasonPendingRevocations = "PendingRevocations"
	ReasonCertificatesDue    = "CertificatesDue"
)

// Decision is what the controller does about a cluster.
type Decision struct {
	Action Action
	// Job is the job to start. It is only used with Start.
	Job Job
	// Reason and Message explain the decision in the Cluster's Progressing condition.
	Reason, Message string
	// After is how long to wait. It is only used with Wait.
	After time.Duration
}

// Decide decides what the controller does about a cluster. There is only one run at a time.
//
// Reasons to stop or not to start:
//
//   - An Operation that waits for the cluster's Lease goes first. A running job stops at its next safe
//     point, and no new one starts.
//   - A running job also stops at its next safe point if the cluster is paused or its target has
//     changed. Otherwise it continues.
//   - Nothing starts on a paused cluster.
//
// After an unfinished run:
//
//   - A run left by another executor blocks the cluster until the operator finishes it or marks it
//     as abandoned.
//   - The controller resumes its own run if the target is still the same. A failed, paused or fenced
//     run first waits for RetryAfter. If the nodes already run what they should, for example because
//     the operator changed them with chalkctl, the run counts as done.
//   - The engine cannot resume a record without an orchestration policy. Such a run waits until the
//     operator marks it as abandoned.
//   - If the target has changed, the run is not resumed. A new run waits until the open trials of the
//     old one end, because the nodes roll them back by themselves.
//
// After a run that ended or did not start:
//
//   - If the trial of a delivery was rolled back, nothing is tried until the target changes.
//   - After a successful run, no other run for the same target starts until every drifting node has
//     been read again.
//   - If a run failed to start and there is no newer record, it is tried again after RetryAfter, or
//     once the Cluster's spec changes. The operator may, for example, have allowed a disruption.
//
// Otherwise the first of these that applies is started:
//
//  1. An upgrade, if a node runs a different image than its pool.
//  2. A delivery, if a node runs a different config than its desired one.
//  3. A bring-up, if BringUp is true.
//  4. The pending revocations, at most once per RetryAfter.
//  5. A renewal of the node certificates that are due, if Renews is true. Each node must have been
//     read after the last renewal ended.
//
// Upgrades, deliveries and renewals only consider and change nodes that the controller reaches and
// that are not locked.
func Decide(s State) Decision {
	d := decide(s)
	d.Job.Generation = s.Generation
	if a := s.Attempt; d.Action == Start && a != nil && a.Generation == s.Generation && (s.Last == nil || !s.Last.Updated.After(a.At)) {
		if wait := a.At.Add(s.RetryAfter).Sub(s.Now); wait > 0 {
			return attemptWait(a, s.Now, wait)
		}
	}
	return d
}

// decide implements Decide, except for the wait after a failed attempt.
func decide(s State) Decision {
	if s.Queued != "" {
		if s.Active != nil {
			return Decision{Action: Stop, Reason: ReasonOperationQueued,
				Message: fmt.Sprintf("Operation %s waits for the cluster's Lease: the run stops at its next safe point", s.Queued)}
		}
		return Decision{Action: Nothing, Reason: ReasonOperationQueued,
			Message: fmt.Sprintf("Operation %s waits for the cluster's Lease; the controller starts no run before it ran", s.Queued)}
	}
	if a := s.Active; a != nil {
		switch {
		case s.Paused:
			return Decision{Action: Stop, Reason: ReasonPaused, Message: "the cluster is paused: the run stops at its next safe point"}
		case a.Target != s.Target:
			return Decision{Action: Stop, Reason: ReasonSpecChanged, Message: "the desired images or config changed: the run stops at its next safe point and is planned again"}
		}
		return Decision{Action: Nothing, Reason: ReasonRunning, Message: "a run changes the cluster's nodes"}
	}
	if s.Paused {
		return Decision{Action: Nothing, Reason: ReasonPaused, Message: "the cluster is paused, so the controller starts no run"}
	}
	job := Job{Target: s.Target}
	var image, config, left []string
	for _, m := range s.Members {
		job.All = append(job.All, m.Name)
		if !m.eligible() {
			if !m.Locked && (m.imageDrift() || m.configDrift()) {
				left = append(left, m.Name)
			}
			continue
		}
		job.Nodes = append(job.Nodes, m.Name)
		if m.Unreported {
			job.Await = append(job.Await, m.Name)
		}
		switch {
		case m.imageDrift():
			image = append(image, m.Name)
		case m.configDrift():
			config = append(config, m.Name)
		}
	}
	slices.Sort(job.All)
	slices.Sort(job.Nodes)
	slices.Sort(job.Await)
	note := ""
	if len(left) > 0 {
		slices.Sort(left)
		note = fmt.Sprintf("; %s not reached and left out", strs.And(left))
	}
	l := s.Last
	if l != nil && s.Abandoned != "" && l.ID == s.Abandoned {
		l = nil
	}
	// --8<-- [start:unfinished]
	if l.Unfinished() {
		if executor := cmp.Or(l.Executor, l.Fence.Executor); !strings.HasPrefix(executor, ExecutorPrefix) {
			return Decision{Action: Nothing, Reason: ReasonForeignRun,
				Message: fmt.Sprintf("run %s of %s is unfinished (%s); the controller starts no run until it is finished with chalkctl or marked abandoned", l.ID, cmp.Or(executor, "an unnamed executor"), l.State)}
		}
		if s.LastTarget == s.Target {
			if done(s, l, job.Nodes, slices.Concat(image, config)) {
				return Decision{Action: Nothing, Reason: ReasonUpToDate,
					Message: fmt.Sprintf("run %s is unfinished (%s), but every node the controller reaches runs its desired image and config, so the controller takes it as done%s", l.ID, l.State, note)}
			}
			if l.Policies == nil {
				return Decision{Action: Nothing, Reason: ReasonNotResumable, Message: notResumable(l)}
			}
			if l.State == engine.Failed || l.State == engine.Paused || l.State == engine.FencedOut {
				if wait := l.Updated.Add(s.RetryAfter).Sub(s.Now); wait > 0 {
					return retryWait(l, s.Now, wait)
				}
			}
			job.Kind, job.Resume = l.Kind, l
			return Decision{Action: Start, Job: job, Reason: ReasonResume, Message: fmt.Sprintf("resuming run %s (%s)", l.ID, l.State)}
		}
		if end := trialsEnd(l); end.After(s.Now) {
			wait := end.Sub(s.Now)
			return Decision{Action: Wait, After: wait, Reason: ReasonTrialWait,
				Message: fmt.Sprintf("run %s left a trial open until %s, which its node rolls back by itself; the controller starts a new run once it ends", l.ID, end.UTC().Format(time.RFC3339))}
		}
	}
	// --8<-- [end:unfinished]
	if l != nil && l.State == engine.RolledBack && s.LastTarget == s.Target {
		return Decision{Action: Nothing, Reason: ReasonRolledBack,
			Message: fmt.Sprintf("run %s ended with its trial rolled back; the controller tries again once the desired config changes", l.ID)}
	}
	if l != nil && l.State == engine.Succeeded && s.LastTarget == s.Target {
		if unread := readBefore(s.Members, slices.Concat(image, config), l.Updated); len(unread) > 0 {
			return Decision{Action: Nothing, Reason: ReasonUpToDate,
				Message: fmt.Sprintf("run %s succeeded; the controller looks again once it read %s again", l.ID, strs.And(unread))}
		}
	}
	switch {
	case len(image) > 0:
		job.Kind = engine.KindUpgrade
		return Decision{Action: Start, Job: job, Reason: ReasonImageDrift, Message: fmt.Sprintf("upgrading: %s %s another image than its pool's%s", strs.And(image), runsVerb(image), note)}
	case len(config) > 0:
		job.Kind = engine.KindDeliver
		return Decision{Action: Start, Job: job, Reason: ReasonConfigDrift, Message: fmt.Sprintf("delivering config: %s %s another config than the desired one%s", strs.And(config), runsVerb(config), note)}
	case s.BringUp:
		return Decision{Action: Start, Job: job, Reason: ReasonBringUp, Message: "bringing the cluster up" + note}
	case len(s.Pending) > 0 && !s.Now.Before(s.Maintained[KindRevocations].Add(s.RetryAfter)):
		job.Kind, job.Nodes = KindRevocations, nil
		return Decision{Action: Start, Job: job, Reason: ReasonPendingRevocations,
			Message: "running the pending revocations of " + strs.And(s.Pending)}
	case s.Renews && len(due(s)) > 0:
		job.Kind, job.Nodes = KindRenew, due(s)
		return Decision{Action: Start, Job: job, Reason: ReasonCertificatesDue,
			Message: fmt.Sprintf("renewing the node certificates of %s, which are due", strs.And(job.Nodes))}
	}
	return Decision{Action: Nothing, Reason: ReasonUpToDate, Message: "every node the controller reaches runs its desired image and config" + note}
}

// due returns the nodes whose certificate is due for renewal, sorted by name. It leaves out nodes
// that are locked, not reached, or not read since the last renewal ended.
func due(s State) []string {
	var out []string
	for _, m := range s.Members {
		if m.eligible() && !m.RenewAt.IsZero() && !s.Now.Before(m.RenewAt) && m.Observed.After(s.Maintained[KindRenew]) {
			out = append(out, m.Name)
		}
	}
	slices.Sort(out)
	return out
}

// notResumable says why the controller cannot resume the run l, and what the operator can do.
func notResumable(l *engine.Record) string {
	var held []string
	for _, stage := range l.Plan {
		for name, n := range stage.Nodes {
			if n != nil && (n.Held || n.State == engine.Holding) && !slices.Contains(held, name) {
				held = append(held, name)
			}
		}
	}
	first := ""
	if len(held) > 0 {
		slices.Sort(held)
		first = fmt.Sprintf("it may still hold %s, which to release first; ", strs.And(held))
	}
	return fmt.Sprintf("run %s is unfinished (%s) and cannot be resumed, as an older controller recorded it without its orchestration policy; %sthe controller starts no run until it is marked abandoned", l.ID, l.State, first)
}

// retryWait returns the decision to wait until now+wait before the failed, paused or fenced run l
// is resumed. If the run paused because of the cluster's health, the reason says so. The message
// has the time of the retry, not the remaining wait, so it stays correct while waiting.
func retryWait(l *engine.Record, now time.Time, wait time.Duration) Decision {
	at := retryAt(now, wait)
	if l.State == engine.Paused && l.Reason == engine.PausedDegraded {
		health := "is not OK"
		if l.Health != nil {
			health = "says " + l.Health.String()
		}
		return Decision{Action: Wait, After: wait, Reason: ReasonDegraded,
			Message: fmt.Sprintf("run %s paused: the cluster's health %s; the controller resumes it at %s", l.ID, health, at)}
	}
	return Decision{Action: Wait, After: wait, Reason: ReasonRetryWait,
		Message: fmt.Sprintf("run %s %s; the controller resumes it at %s", l.ID, strings.ToLower(string(l.State)), at)}
}

// attemptWait returns the decision to wait until now+wait before the failed attempt a is tried
// again. If the engine refused because of the cluster's health, the reason says so.
func attemptWait(a *Attempt, now time.Time, wait time.Duration) Decision {
	reason, what := ReasonRetryWait, "the run failed to start"
	if a.Degraded {
		reason, what = ReasonDegraded, "the run did not start on a degraded cluster"
	}
	return Decision{Action: Wait, After: wait, Reason: reason,
		Message: fmt.Sprintf("%s: %s; the controller tries again at %s, or once the Cluster's spec changes", what, a.Err, retryAt(now, wait))}
}

// retryAt returns now+wait for a message, in UTC and rounded to the second.
func retryAt(now time.Time, wait time.Duration) string {
	return now.Add(wait).UTC().Round(time.Second).Format(time.RFC3339)
}

// done reports whether the unfinished run l has nothing left to do. That is the case if:
//
//   - no node that the controller reaches drifts, and each was read after the run ended
//   - no trial of the run is open
//   - the cluster does not need a bring-up
//
// nodes are the nodes that the controller reaches and that are not locked. drift are those of them
// that drift.
func done(s State, l *engine.Record, nodes, drift []string) bool {
	return len(drift) == 0 && !s.BringUp && !trialsEnd(l).After(s.Now) && len(readBefore(s.Members, nodes, l.Updated)) == 0
}

// readBefore returns the nodes in names that the controller has not read after since.
func readBefore(members []Member, names []string, since time.Time) []string {
	var unread []string
	for _, m := range members {
		if slices.Contains(names, m.Name) && !m.Observed.After(since) {
			unread = append(unread, m.Name)
		}
	}
	slices.Sort(unread)
	return unread
}

// trialsEnd returns the latest deadline of the trials that the run l left open on its nodes, or
// zero if there are none.
func trialsEnd(l *engine.Record) time.Time {
	var end time.Time
	for _, st := range l.Plan {
		for _, n := range st.Nodes {
			if n.State == engine.Trial && n.Trial != nil && n.Trial.Deadline.After(end) {
				end = n.Trial.Deadline
			}
		}
	}
	return end
}

func runsVerb(nodes []string) string {
	if len(nodes) == 1 {
		return "runs"
	}
	return "run"
}
