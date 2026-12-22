// Package runs runs config delivery, upgrades and bring-up on a cluster's installed nodes for the
// controller, through chalkos's SDK, as chalkctl config apply and chalkctl upgrade run them:
// Decide says when to run what. It knows nothing of Kubernetes objects.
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

// Member is what Decide reads of a node of the cluster.
type Member struct {
	Name string
	// Locked leaves the node out of runs over the cluster.
	Locked bool
	// Reached is set when the controller's last read of the node succeeded.
	Reached bool
	// Config and DesiredConfig are the version of the config the node runs and of the one it
	// should run; Image and DesiredImage the root hashes. Empty is unknown.
	Config, DesiredConfig string
	Image, DesiredImage   string
	// Observed is when the controller last read the config and image the node runs; zero is
	// never. A drift read before the last run ended may predate the run, so it starts nothing
	// after a run that succeeded.
	Observed time.Time
	// RenewAt is from when the node's certificate is due for renewal; zero is unknown, never due.
	RenewAt time.Time
	// Unjoined is set when the controller's last read found the node holding no materials, as a
	// node installed after the cluster's bootstrap until it joins.
	Unjoined bool
	// Unreported is set on an installed node the controller provisioned as a replacement whose
	// Joined condition is not True yet, though it holds materials: a bring-up waits for its
	// joined and reports it.
	Unreported bool
}

// eligible reports whether a run over the cluster changes the node.
func (m Member) eligible() bool { return m.Reached && !m.Locked }

func (m Member) imageDrift() bool {
	return m.Image != "" && m.DesiredImage != "" && m.Image != m.DesiredImage
}

func (m Member) configDrift() bool { return m.DesiredConfig != "" && m.Config != m.DesiredConfig }

// TargetOf is the digest of what the members should run: each one's desired image, desired config
// and lock. A run planned from one target is stale once the cluster's target is another.
func TargetOf(members []Member) string {
	lines := make([]string, 0, len(members))
	for _, m := range members {
		lines = append(lines, fmt.Sprintf("%s %s %s %t", m.Name, m.DesiredImage, m.DesiredConfig, m.Locked))
	}
	slices.Sort(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// The kinds of maintenance jobs, which change no node's image or config and save no run record.
const (
	// KindRenew renews the node certificates of Job.Nodes.
	KindRenew engine.Kind = "renew"
	// KindRevocations runs the cluster's pending revocations.
	KindRevocations engine.Kind = "revocations"
)

// Job is a run of a cluster's nodes the controller executes.
type Job struct {
	// Kind is engine.KindUpgrade, engine.KindDeliver or a maintenance job's kind; empty brings
	// the cluster up and runs nothing else.
	Kind engine.Kind
	// Nodes are the nodes the run changes: the unlocked ones the controller reaches, in name
	// order. All are every node of the cluster, whose fences the run raises.
	Nodes, All []string
	// Target is the cluster's target the job was planned from.
	Target string
	// Resume is the unfinished run the job resumes; nil starts a new one.
	Resume *engine.Record
	// Generation is the Cluster's metadata.generation the job was decided from.
	Generation int64
	// Await are the Unreported nodes among Nodes, whose joined the job's bring-up waits for.
	Await []string
}

// State is what Decide decides from.
type State struct {
	// Paused is set when the Cluster is paused.
	Paused bool
	// Queued names an Operation of the cluster that waits for its Lease or holds it; "" for none.
	// Operations go first.
	Queued  string
	Members []Member
	// BringUp is set while the cluster's images declare a bootstrap the secrets store does not
	// record, or one that it records and a node that holds no materials has not joined.
	BringUp bool
	// Renews is set when the controller renews the cluster's node certificates: its flavor does
	// not renew them itself.
	Renews bool
	// Pending are the names whose revocation the cluster's secrets store records pending.
	Pending []string
	// Maintained is when the last maintenance job of each kind ended without an error.
	Maintained map[engine.Kind]time.Time
	// Target is the cluster's target, TargetOf its members.
	Target string
	// Last is the record of the cluster's last run, LastTarget the target it was planned from.
	Last       *engine.Record
	LastTarget string
	// Abandoned is the ID of a run the operator marked abandoned, which Decide treats as over.
	Abandoned string
	// Active is the job that runs on the cluster now; nil without one.
	Active *Job
	// Attempt is the controller's last start or resume of a run of the cluster that failed
	// before the engine saved a record of it; nil without one.
	Attempt *Attempt
	// Generation is the Cluster's metadata.generation, which a change of its spec raises.
	Generation int64
	// Now is the time of the decision, and RetryAfter how long a failed, paused or fenced run, or
	// a failed attempt, waits before it is tried again.
	Now        time.Time
	RetryAfter time.Duration
}

// Attempt is a start or resume of a run that failed before the engine saved a record of it, such
// as one the engine refused for the cluster's health, a resume refused because a node of the run
// is not reached, or a plan that could not read the registry. The caller sets it from the error of
// the last job it started; a record updated after At, or a change of the Cluster's spec,
// supersedes it.
type Attempt struct {
	// At is when the job ended, and Err its error.
	At  time.Time
	Err string
	// Generation is the Job's: the Cluster's metadata.generation it was decided from.
	Generation int64
	// Degraded is set when the engine refused to start the run because the cluster's health was
	// not OK.
	Degraded bool
}

// Action is what Decide asks of the controller.
type Action string

const (
	// Nothing changes: the cluster is up to date, paused, or a job runs as it should.
	Nothing Action = "Nothing"
	// Start starts the decision's Job.
	Start Action = "Start"
	// Stop asks the job that runs to stop at its next safe point.
	Stop Action = "Stop"
	// Wait looks again after the decision's After.
	Wait Action = "Wait"
)

// The reasons of decisions, which the Cluster's Progressing condition carries.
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
	// ReasonNotResumable is an unfinished run of the controller whose record names no orchestration
	// policy, as an older controller saved it.
	ReasonNotResumable = "NotResumable"
	ReasonTrialWait    = "TrialWait"
	// ReasonDegraded is a run that waits for its cluster's health, which is not OK.
	ReasonDegraded = "Degraded"
	// ReasonOperationQueued is a cluster whose run waits for an Operation.
	ReasonOperationQueued = "OperationQueued"
	// ReasonPendingRevocations and ReasonCertificatesDue start maintenance jobs.
	ReasonPendingRevocations = "PendingRevocations"
	ReasonCertificatesDue    = "CertificatesDue"
)

// Decision is what the controller does about a cluster.
type Decision struct {
	Action Action
	// Job is the job to start, for Start.
	Job Job
	// Reason and Message say why, for the Cluster's Progressing condition.
	Reason, Message string
	// After is how long to wait, for Wait.
	After time.Duration
}

// Decide decides what the controller does about a cluster, one run at a time:
//
//   - An Operation that waits for the cluster's Lease goes first: a run that goes on stops at its
//     next safe point, and none starts.
//   - A job that runs is asked to stop, at its next safe point, once the cluster is paused or its
//     target is not the one it was planned from; otherwise it goes on.
//   - Nothing starts on a paused cluster.
//   - An unfinished run another executor left, such as chalkctl, is neither resumed nor replaced
//     until the operator finishes it or marks it abandoned.
//   - The controller's own unfinished run of the cluster's target is resumed, a failed, paused or
//     fenced one once RetryAfter passed since it ended. It is taken as done instead once its nodes
//     run what they should, as after the operator changed them with chalkctl.
//   - One of the cluster's target whose record names no orchestration policy, which the engine does
//     not resume, waits until the operator marks it abandoned.
//   - Its unfinished run of another target is not resumed, but a new run waits for the trials it
//     left open to end, as the nodes roll them back by themselves.
//   - A delivery whose trial rolled back is not tried again until the target changes, and a run
//     that succeeded starts no other of its target until each drifting node was read after it.
//   - A run that failed to start, with no record newer, is not tried again until RetryAfter
//     passed or the Cluster's spec changed, as when the operator allows a disruption the run
//     was refused for.
//   - Otherwise a node that runs another image than its pool's starts an upgrade, else a node
//     that runs another config than its desired one starts a delivery, else a cluster to bring up
//     starts a bring-up alone. Only the unlocked nodes the controller reaches count, and only they
//     are changed.
//   - With nothing of that to do, the cluster's pending revocations run, at most once per
//     RetryAfter, else the due node certificates of the nodes it reaches are renewed, when Renews
//     holds, each node read after the last renewal ended.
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

// decide is Decide, but for a failed attempt.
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

// due are the nodes the controller reaches and that are not locked whose node certificate is due,
// each read after the last renewal ended, in name order.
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

// notResumable says why the controller does not resume the run l and what to do about it.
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

// retryWait waits before the failed, paused or fenced run l is resumed, at now+wait; a run paused
// for its cluster's health says so. The message names the time, which stays true until then.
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

// attemptWait waits before the failed attempt a is tried again, at now+wait; one the cluster's
// health refused says so.
func attemptWait(a *Attempt, now time.Time, wait time.Duration) Decision {
	reason, what := ReasonRetryWait, "the run failed to start"
	if a.Degraded {
		reason, what = ReasonDegraded, "the run did not start on a degraded cluster"
	}
	return Decision{Action: Wait, After: wait, Reason: reason,
		Message: fmt.Sprintf("%s: %s; the controller tries again at %s, or once the Cluster's spec changes", what, a.Err, retryAt(now, wait))}
}

// retryAt is the time now+wait, to the second in UTC, as a message names when the controller
// tries again.
func retryAt(now time.Time, wait time.Duration) string {
	return now.Add(wait).UTC().Round(time.Second).Format(time.RFC3339)
}

// done reports whether the unfinished run l of the cluster's target has nothing left to do: no
// node the controller reaches drifts, each was read after the run ended, no trial of the run is
// open, and the cluster is not to be brought up. nodes is the nodes the controller reaches, and
// drift those of them that drift.
func done(s State, l *engine.Record, nodes, drift []string) bool {
	return len(drift) == 0 && !s.BringUp && !trialsEnd(l).After(s.Now) && len(readBefore(s.Members, nodes, l.Updated)) == 0
}

// readBefore is the nodes, of names, the controller last read before since.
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

// trialsEnd is the latest deadline of the trials the run l left open on its nodes; zero without
// one.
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
