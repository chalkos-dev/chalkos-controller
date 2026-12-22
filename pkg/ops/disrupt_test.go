package ops_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/fleet"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/hook"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver/delivertest"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/sdk/simnode"
	"github.com/chalkos-dev/chalkos/pkg/testwait"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// memOp is an Operation's status.disruption in memory.
type memOp struct {
	mu sync.Mutex
	d  v1.OperationDisruption
}

func (m *memOp) Disruption(context.Context) (*v1.OperationDisruption, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.d.DeepCopy(), nil
}

func (m *memOp) UpdateDisruption(_ context.Context, change func(*v1.OperationDisruption) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.d.DeepCopy()
	if err := change(d); err != nil {
		return err
	}
	m.d = *d
	return nil
}

// DisruptionStore keeps the record in the Operation's status and every fence it saves in the
// cluster's record too, so the cluster's next run takes a token above it.
func TestDisruptionStore(t *testing.T) {
	op := &memOp{}
	cluster := &engine.MemoryStore{}
	s := &ops.DisruptionStore{Op: op, Cluster: cluster}
	rec := &engine.Record{APIVersion: engine.APIVersion, Cluster: "lab", Fence: engine.RecordFence{Cluster: "lab", Generation: 7}}
	v, err := s.Save(t.Context(), rec, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(t.Context(), rec, "stale"); !errors.Is(err, engine.ErrConflict) {
		t.Errorf("a stale save: %v", err)
	}
	got, _, _ := cluster.Load(t.Context())
	if got == nil || got.Fence.Generation != 7 || got.Cluster != "lab" {
		t.Errorf("the cluster's record holds %+v", got)
	}
	back, version, err := s.Load(t.Context())
	if err != nil || version != v || back.Fence.Generation != 7 {
		t.Errorf("Load = %+v %q %v", back, version, err)
	}
	// A cluster record ahead of the fence stays as it is.
	ahead := &engine.Record{APIVersion: engine.APIVersion, ID: "lab-up", Cluster: "lab", Fence: engine.RecordFence{Cluster: "lab", Generation: 9}}
	_, cv, _ := cluster.Load(t.Context())
	if _, err := cluster.Save(t.Context(), ahead, cv); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(t.Context(), rec, v); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := cluster.Load(t.Context()); got.Fence.Generation != 9 || got.ID != "lab-up" {
		t.Errorf("the cluster's record went back to %+v", got)
	}
}

// A record an older controller saved in the Operation's status reads with its token.
func TestDisruptionStoreReadsAnOlderRecord(t *testing.T) {
	op := &memOp{d: v1.OperationDisruption{Version: 2, Record: &apiextensionsv1.JSON{Raw: []byte(
		`{"apiVersion": "engine.chalkos.dev/v1alpha1", "cluster": "lab", "fence": {"cluster": "lab", "generation": 7}}`)}}}
	rec, version, err := (&ops.DisruptionStore{Op: op, Cluster: &engine.MemoryStore{}}).Load(t.Context())
	if err != nil || version != "2" || rec.Fence.Generation != 7 {
		t.Errorf("Load = %+v %q %v", rec, version, err)
	}
}

// disruptDescriptor holds a node with a drain on the other node, behind a quorum gate there, and
// releases it with an uncordon that runs also when the run fails.
const disruptDescriptor = `{"apiVersion": "orchestration.chalkos.dev/v1alpha1", "flavor": "chalktest",
	"phases": {
		"beforeReboot": {"timeout": "1m",
			"gates": [{"hook": "quorum", "on": {"each": "node.name != target.name"}}],
			"actions": [{"hook": "drain", "on": {"anyOf": "node.name != target.name"}}]},
		"afterReboot": {"actions": [{"hook": "uncordon", "on": {"anyOf": "node.name != target.name"}, "completion": true}]}}}`

// disruptLab is a disruption's environment over the simulated nodes n1 and n2 of the cluster lab,
// whose images carry disruptDescriptor, with the cluster's record in memory and a fake Machine.
type disruptLab struct {
	env     *ops.Env
	sim     *simnode.Cluster
	cluster *engine.MemoryStore
	m       *fakeMachine
}

func newDisruptLab(t *testing.T) *disruptLab {
	t.Helper()
	return newDisruptLabOf(t, disruptDescriptor)
}

// newDisruptLabOf is newDisruptLab with the nodes' images carrying descriptor.
func newDisruptLabOf(t *testing.T, descriptor string) *disruptLab {
	t.Helper()
	table := simnode.Table(t, "chalktest",
		hook.Read("quorum", func(context.Context, hook.Call, hook.None) hook.Result[hook.None] { return hook.OK(hook.None{}, "") }, hook.Reasons("LAGGING")),
		hook.Write("drain", func(context.Context, hook.Call, hook.None) hook.Result[hook.None] { return hook.OK(hook.None{}, "") }),
		hook.Write("uncordon", func(context.Context, hook.Call, hook.None) hook.Result[hook.None] { return hook.OK(hook.None{}, "") }))
	root := bytes.Repeat([]byte{1}, 32)
	l := &disruptLab{cluster: &engine.MemoryStore{}}
	l.sim = simnode.New("lab", []byte(descriptor), table,
		&simnode.Node{Name: "n1", Running: root, Version: "v1"}, &simnode.Node{Name: "n2", Running: root, Version: "v1"})
	l.m = &fakeMachine{store: &ops.DisruptionStore{Op: &memOp{}, Cluster: l.cluster}}
	view := l.sim.View("controller/test/n1-disrupt")
	l.env = &ops.Env{Cluster: delivertest.Cluster(t, "n1", "n2"), Nodes: view, Dial: view.Dial, Store: l.cluster,
		Executor: "controller/test/n1-disrupt", Poll: time.Second, Timeout: time.Minute, Disruption: l.m, Overdue: time.Minute}
	return l
}

// hooks are the hook calls the nodes ran, as "drain on n2", without replays.
func (l *disruptLab) hooks() []string {
	var out []string
	for _, e := range l.sim.History() {
		if e.Kind == simnode.KindHook && !e.Replayed && e.Hook != "quorum" {
			out = append(out, e.Hook+" on "+e.Node)
		}
	}
	return out
}

// fakeMachine is a Machine with a disrupt request, and its Operation's status.disruption.
type fakeMachine struct {
	mu                 sync.Mutex
	reason             string
	approved, returned time.Time
	// clearAfter clears the request once that many polls after the approval asked for it.
	clearAfter                 int
	polls                      int
	approves, returns, overdue int
	store                      engine.Store
	// shown is whether the Machine's condition shows the approval; stopAtApprove has Approve
	// show it and fail before it stamps it, as a controller that stops between the two writes.
	shown, stopAtApprove bool
}

func (m *fakeMachine) Requested(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.approved.IsZero() && m.clearAfter > 0 {
		if m.polls++; m.polls >= m.clearAfter {
			m.reason = ""
		}
	}
	return m.reason, nil
}

func (m *fakeMachine) State(context.Context) (time.Time, time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.approved, m.returned, nil
}

func (m *fakeMachine) Approve(context.Context, string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.approves++
	m.shown = true
	if m.stopAtApprove {
		return errors.New("the controller stopped")
	}
	m.approved = time.Now()
	return nil
}

func (m *fakeMachine) Recover(context.Context) (time.Time, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.shown && m.approved.IsZero() {
		m.approved = time.Now()
	}
	return m.approved, nil
}

func (m *fakeMachine) Returned(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.returns++
	m.returned = time.Now()
	return nil
}

func (m *fakeMachine) Overdue(context.Context, time.Duration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.overdue++
	return nil
}

func (m *fakeMachine) Store() engine.Store { return m.store }

func (m *fakeMachine) set(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reason = reason
}

func disruptJob() ops.Job {
	return ops.Job{Name: "n1-disrupt", UID: "uid-d", Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "lab"}, Disrupt: &v1.NameOperation{Name: "n1"}}}
}

// started is the job of a retry: the Operation started before.
func started(job ops.Job) ops.Job {
	now := metav1.Now()
	job.Status.Started = &now
	return job
}

// A disruption holds the node, approves it, waits for the request to clear, and releases the node
// once it is back; the cluster's record takes its token.
func TestDisruptApprovesAndReleases(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newDisruptLab(t)
		l.m.set("fw")
		l.m.clearAfter = 2
		out, err := ops.Execute(t.Context(), l.env, disruptJob())
		if err != nil || out.Phase != v1.OperationSucceeded || out.Reason != ops.ReasonDone || out.Fence == "" {
			t.Fatalf("%+v, %v", out, err)
		}
		if l.m.approves != 1 || l.m.returns != 1 || l.m.overdue != 0 {
			t.Errorf("approved %d, returned %d, overdue %d", l.m.approves, l.m.returns, l.m.overdue)
		}
		if got, want := l.hooks(), []string{"drain on n2", "uncordon on n2"}; !slices.Equal(got, want) {
			t.Errorf("hooks %q, want %q", got, want)
		}
		if rec, _, _ := l.cluster.Load(t.Context()); rec == nil || rec.Fence.String() != out.Fence {
			t.Errorf("the cluster's record holds %+v, the run took %s", rec, out.Fence)
		}
	})
}

// A hand-made Operation, for a Machine without a request, is refused on its first attempt.
func TestDisruptRefusesWithoutARequest(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newDisruptLab(t)
		_, err := ops.Execute(t.Context(), l.env, disruptJob())
		if _, refused := errors.AsType[*ops.Refused](err); !refused || !strings.Contains(err.Error(), "fleet.chalkos.dev/disrupt") {
			t.Fatalf("err = %v", err)
		}
	})
}

// A retry whose request cleared meanwhile is cancelled, and no hook runs.
func TestDisruptCancelledOnARetry(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newDisruptLab(t)
		out, err := ops.Execute(t.Context(), l.env, started(disruptJob()))
		if err != nil || out.Phase != v1.OperationSucceeded || out.Reason != ops.ReasonCancelled {
			t.Fatalf("%+v, %v", out, err)
		}
		if got := l.hooks(); len(got) != 0 {
			t.Errorf("hooks %q", got)
		}
	})
}

// A request withdrawn while the node is held releases it without an approval.
func TestDisruptWithdrawnDuringTheHold(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newDisruptLab(t)
		l.m.set("fw")
		l.sim.OnCall = func(hook, _ string) {
			if hook == "drain" {
				l.m.set("")
			}
		}
		out, err := ops.Execute(t.Context(), l.env, disruptJob())
		if err != nil || out.Phase != v1.OperationSucceeded || out.Reason != ops.ReasonCancelled {
			t.Fatalf("%+v, %v", out, err)
		}
		if got, want := l.hooks(), []string{"drain on n2", "uncordon on n2"}; !slices.Equal(got, want) || l.m.approves != 0 {
			t.Errorf("hooks %q, want %q; approved %d times", got, want, l.m.approves)
		}
	})
}

// A disruption approved longer than Overdue warns once and keeps the node held.
func TestDisruptWarnsOnceWhenOverdue(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newDisruptLab(t)
		l.m.set("fw")
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		_, err := ops.Execute(ctx, l.env, disruptJob())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v", err)
		}
		if l.m.overdue != 1 {
			t.Errorf("overdue %d times", l.m.overdue)
		}
		if got, want := l.hooks(), []string{"drain on n2"}; !slices.Equal(got, want) {
			t.Errorf("hooks %q, want %q", got, want)
		}
	})
}

// A disruption resumed after its approval, as after a restart, does not hold the node again; it
// waits for the request to clear and releases the node.
func TestDisruptResumesAfterApproval(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newDisruptLab(t)
		l.m.set("fw")
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := ops.Execute(ctx, l.env, disruptJob()); err == nil {
			t.Fatal("the first attempt ended")
		}
		if l.m.approves != 1 {
			t.Fatalf("approved %d times", l.m.approves)
		}
		l.m.clearAfter = 1
		out, err := ops.Execute(t.Context(), l.env, started(disruptJob()))
		if err != nil || out.Phase != v1.OperationSucceeded || out.Reason != ops.ReasonDone {
			t.Fatalf("%+v, %v", out, err)
		}
		if got, want := l.hooks(), []string{"drain on n2", "uncordon on n2"}; !slices.Equal(got, want) || l.m.approves != 1 || l.m.returns != 1 {
			t.Errorf("hooks %q, want %q; approved %d, returned %d", got, want, l.m.approves, l.m.returns)
		}
	})
}

// An attempt that showed the approval on the Machine and stopped before it stamped it leaves the
// node held: the infrastructure acts and clears the request, and the resumed run waits for the
// node and releases it, approving nothing twice, instead of cancelling.
func TestDisruptRecoversAShownApproval(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newDisruptLab(t)
		l.m.set("fw")
		l.m.stopAtApprove = true
		if _, err := ops.Execute(t.Context(), l.env, disruptJob()); err == nil || !strings.Contains(err.Error(), "the controller stopped") {
			t.Fatalf("the first attempt: %v", err)
		}
		if rec, _, _ := l.m.store.Load(t.Context()); !rec.Unfinished() {
			t.Fatalf("the first attempt left %+v", rec)
		}
		l.m.stopAtApprove = false
		l.m.set("")
		out, err := ops.Execute(t.Context(), l.env, started(disruptJob()))
		if err != nil || out.Phase != v1.OperationSucceeded || out.Reason != ops.ReasonDone {
			t.Fatalf("%+v, %v", out, err)
		}
		if l.m.approves != 1 || l.m.returns != 1 {
			t.Errorf("approved %d, returned %d", l.m.approves, l.m.returns)
		}
	})
}

// A hold whose gate denies fails with an error the Operation retries, not a refusal; the retry
// holds the node once the gate passes.
func TestDisruptHoldDenied(t *testing.T) {
	testwait.Bubble(t, func(t *testing.T) {
		l := newDisruptLab(t)
		l.m.set("fw")
		l.sim.Nodes["n2"].Script = map[string][]string{"quorum": {"DENIED LAGGING n2 lags behind"}}
		_, err := ops.Execute(t.Context(), l.env, disruptJob())
		if _, refused := errors.AsType[*ops.Refused](err); err == nil || refused || !strings.Contains(err.Error(), "lags behind") {
			t.Fatalf("err = %v", err)
		}
		if l.m.approves != 0 || slices.Contains(l.hooks(), "drain on n2") {
			t.Errorf("approved %d times; hooks %q", l.m.approves, l.hooks())
		}
		func() {
			defer l.sim.Lock()()
			l.sim.Nodes["n2"].Script = nil
		}()
		l.m.clearAfter = 1
		out, err := ops.Execute(t.Context(), l.env, started(disruptJob()))
		if err != nil || out.Reason != ops.ReasonDone || l.m.approves != 1 {
			t.Fatalf("the retry: %+v, %v; approved %d times", out, err, l.m.approves)
		}
	})
}

// disruptiveDescriptor is disruptDescriptor with a disruptive gate on the target, whose condition
// holds in a cluster of fewer than three nodes, as an etcd quorum gate's does for a voter.
const disruptiveDescriptor = `{"apiVersion": "orchestration.chalkos.dev/v1alpha1", "flavor": "chalktest",
	"phases": {
		"beforeReboot": {"timeout": "1m",
			"gates": [
				{"hook": "quorum", "on": {"each": "node.name != target.name"}},
				{"hook": "quorum", "on": "target", "disruptive": {"when": "cluster.nodes.size() < 3", "reason": "'the cluster loses its quorum while ' + target.name + ' is held'"}}],
			"actions": [{"hook": "drain", "on": {"anyOf": "node.name != target.name"}}]},
		"afterReboot": {"actions": [{"hook": "uncordon", "on": {"anyOf": "node.name != target.name"}, "completion": true}]}}}`

// A disruption whose gate is disruptive is held back, unless the rollout of the Cluster and of the
// node's MachinePool both allow disruption: the error the Operation retries says how to allow it,
// and an allowed hold says the gate's reason.
func TestDisruptDisruptiveGate(t *testing.T) {
	const reason = "the cluster loses its quorum while n1 is held"
	for _, tc := range []struct {
		name          string
		cluster, pool *fleet.Rollout
		allowed       bool
	}{
		{name: "not allowed"},
		{name: "allowed by the cluster", cluster: &fleet.Rollout{AllowDisruption: true}, allowed: true},
		{name: "allowed by the cluster and the pool", cluster: &fleet.Rollout{AllowDisruption: true}, pool: &fleet.Rollout{AllowDisruption: true}, allowed: true},
		{name: "narrowed by the pool", cluster: &fleet.Rollout{AllowDisruption: true}, pool: &fleet.Rollout{MaxUnavailable: 1}},
		{name: "allowed by the pool alone", pool: &fleet.Rollout{AllowDisruption: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testwait.Bubble(t, func(t *testing.T) {
				l := newDisruptLabOf(t, disruptiveDescriptor)
				fc := l.env.Cluster.Fleet()
				fc.Spec.Rollout, fc.Pool("n1").Spec.Rollout = tc.cluster, tc.pool
				var said []string
				l.env.Say = func(format string, args ...any) { said = append(said, fmt.Sprintf(format, args...)) }
				l.m.set("fw")
				l.m.clearAfter = 1
				out, err := ops.Execute(t.Context(), l.env, disruptJob())
				if !tc.allowed {
					_, refused := errors.AsType[*ops.Refused](err)
					if _, disruptive := errors.AsType[*engine.DisruptionError](err); !disruptive || refused ||
						!strings.Contains(err.Error(), reason) || !strings.Contains(err.Error(), "set spec.rollout.allowDisruption on the Cluster") {
						t.Fatalf("err = %v", err)
					}
					if l.m.approves != 0 || len(l.hooks()) != 0 {
						t.Errorf("approved %d times; hooks %q", l.m.approves, l.hooks())
					}
					return
				}
				if err != nil || out.Reason != ops.ReasonDone || l.m.approves != 1 {
					t.Fatalf("%+v, %v; approved %d times", out, err, l.m.approves)
				}
				if !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, "disruptive, allowed") && strings.Contains(s, reason) }) {
					t.Errorf("said %q", said)
				}
			})
		})
	}
}

// A run or a disruption refused for a disruptive gate names the Cluster's field that allows it,
// not chalkctl's flag; other errors stay as they are.
func TestDisruptionHint(t *testing.T) {
	refused := fmt.Errorf("plan: %w", &engine.DisruptionError{Reasons: []string{"no other router carries the routes while router reboots"}})
	got := ops.DisruptionHint(refused).Error()
	if want := "plan: no other router carries the routes while router reboots; set spec.rollout.allowDisruption on the Cluster, and on a MachinePool of the nodes that sets a rollout, to go ahead"; got != want {
		t.Errorf("DisruptionHint = %q, want %q", got, want)
	}
	if strings.Contains(got, "--allow-disruption") {
		t.Errorf("DisruptionHint names chalkctl's flag: %q", got)
	}
	other := errors.New("router does not answer")
	if got := ops.DisruptionHint(other); got != other {
		t.Errorf("DisruptionHint(other) = %v", got)
	}
}
