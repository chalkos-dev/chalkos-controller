package ops

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/sdk/runsetup"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/runrecord"
)

// DisruptionOp is where a DisruptionStore reads and writes the Operation's status.disruption.
type DisruptionOp interface {
	// Disruption reads status.disruption past any cache; nil without one.
	Disruption(ctx context.Context) (*v1.OperationDisruption, error)
	// UpdateDisruption changes status.disruption with change, on the status as it reads it anew
	// for each attempt; change's error ends it with nothing written.
	UpdateDisruption(ctx context.Context, change func(*v1.OperationDisruption) error) error
}

// DisruptionStore is an engine.Store on an Operation's status.disruption.record, with the
// optimistic versions of the cluster's RunStore in status.disruption.version. Each fence it saves
// goes into the cluster's record as well: the cluster's record keeps the last token any executor
// took, which its next run takes a token above.
type DisruptionStore struct {
	Op      DisruptionOp
	Cluster engine.Store
	// OnTrail hears each trail entry; nil drops them.
	OnTrail func(engine.TrailEntry)
}

var _ engine.Store = (*DisruptionStore)(nil)

// Load reads the record in status.disruption.
func (s *DisruptionStore) Load(ctx context.Context) (*engine.Record, string, error) {
	d, err := s.Op.Disruption(ctx)
	if err != nil {
		return nil, "", err
	}
	return disruptionRecord(d)
}

// disruptionRecord is the record d holds and its version; nil and "" without one.
func disruptionRecord(d *v1.OperationDisruption) (*engine.Record, string, error) {
	if d == nil || d.Record == nil {
		return nil, "", nil
	}
	raw, err := runrecord.Upgrade(d.Record.Raw)
	if err != nil {
		return nil, "", fmt.Errorf("status.disruption: %w", err)
	}
	var rec engine.Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, "", fmt.Errorf("the run record in status.disruption: %w", err)
	}
	return &rec, strconv.FormatInt(d.Version, 10), nil
}

// Save writes rec into status.disruption unless the record there moved on from version, an
// error that wraps engine.ErrConflict then, and raises the cluster's record to its fence.
func (s *DisruptionStore) Save(ctx context.Context, rec *engine.Record, version string) (string, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	var saved int64
	if err := s.Op.UpdateDisruption(ctx, func(d *v1.OperationDisruption) error {
		current := ""
		if d.Record != nil {
			current = strconv.FormatInt(d.Version, 10)
		}
		if current != version {
			return engine.ErrConflict
		}
		d.Version++
		d.Record, saved = &apiextensionsv1.JSON{Raw: raw}, d.Version
		return nil
	}); err != nil {
		return "", err
	}
	if err := s.raise(ctx, rec.Fence); err != nil {
		return "", err
	}
	return strconv.FormatInt(saved, 10), nil
}

// raise saves f as the cluster's record's fence when it is newer, again once after another
// writer's conflict.
func (s *DisruptionStore) raise(ctx context.Context, f engine.RecordFence) error {
	if f.Generation == 0 {
		return nil
	}
	var err error
	for range 2 {
		var (
			rec     *engine.Record
			version string
		)
		if rec, version, err = s.Cluster.Load(ctx); err != nil {
			return err
		}
		if rec == nil {
			rec = &engine.Record{APIVersion: engine.APIVersion}
		}
		if rec.Fence.Generation >= f.Generation {
			return nil
		}
		rec.Cluster, rec.Fence = cmp.Or(rec.Cluster, f.Cluster), f
		if _, err = s.Cluster.Save(ctx, rec, version); !errors.Is(err, engine.ErrConflict) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("raise the cluster's run record to fence %s: %w", f, err)
	}
	return nil
}

// Trail hands the entry to OnTrail.
func (s *DisruptionStore) Trail(_ context.Context, e engine.TrailEntry) error {
	if s.OnTrail != nil {
		s.OnTrail(e)
	}
	return nil
}

// The reasons a disrupt Operation succeeds with: the node was handed over, came back and was
// released; or the request cleared before that, and the node was released at once.
const (
	ReasonDone      = "Done"
	ReasonCancelled = "Cancelled"
)

// Disrupt holds the Operation's node for an interruption in place, as its Machine's disrupt
// request asks, and releases it once the request cleared and the node is back. A Machine that
// carries no request when the Operation first starts is refused: the request is what the
// infrastructure clears, so a hand-made Operation would approve nothing. A retry without the
// request is cancelled, unless an earlier attempt left the node held, which the resumed run
// releases. A run the Operation's status records unfinished is resumed, so a restart neither holds
// the node twice nor forgets that it was handed over, also when it stopped between showing the
// approval on the Machine and stamping it.
func Disrupt(ctx context.Context, env *Env, job Job) (Outcome, error) {
	d, name := env.Disruption, job.Spec.Disrupt.Name
	if d == nil {
		return Outcome{}, errors.New("the controller gave the disruption no way to reach its Machine")
	}
	if !slices.Contains(env.Cluster.NodeNames(), name) {
		return Outcome{}, &Refused{Err: fmt.Errorf("%s: no node of cluster %s", name, env.Cluster.Name())}
	}
	rec, _, err := d.Store().Load(ctx)
	if err != nil {
		return Outcome{}, err
	}
	if rec != nil && !rec.Unfinished() {
		// The run ended before the status said so.
		return disrupted(rec), nil
	}
	reason, err := d.Requested(ctx)
	if err != nil {
		return Outcome{}, err
	}
	approved, _, err := d.State(ctx)
	if err != nil {
		return Outcome{}, err
	}
	// An attempt that held the node may have shown the approval on the Machine and stopped before
	// it stamped status.disruption: the infrastructure may have acted on it and cleared the
	// request since, so the resumed run waits for the node instead of releasing it at once.
	if approved.IsZero() && leftHeld(rec) {
		if approved, err = d.Recover(ctx); err != nil {
			return Outcome{}, err
		}
	}
	if reason == "" && approved.IsZero() && !leftHeld(rec) {
		if job.Status.Started == nil && job.Status.Disruption == nil {
			return Outcome{}, &Refused{Err: fmt.Errorf("the Machine %s carries no %s or %s annotation; the controller creates a disrupt Operation for one that does",
				name, api.AnnotationDisrupt, api.AnnotationDisruptRequested)}
		}
		return Outcome{Phase: v1.OperationSucceeded, Reason: ReasonCancelled, Message: "the request cleared before the node was held"}, nil
	}
	e, req, err := planDisruption(env, name, rec)
	if err != nil {
		return Outcome{}, err
	}
	planned, err := e.Plan(ctx, req)
	if err != nil {
		return Outcome{}, DisruptionHint(err)
	}
	var taken engine.Taken
	if req.Resume != nil {
		ctx, taken, err = e.Resume(ctx, planned)
	} else {
		ctx, taken, err = e.Start(ctx, planned)
	}
	if err == nil {
		env.setup().Started(ctx, taken, e.TrustGeneration)
		err = e.Run(ctx)
	}
	end := e.Record()
	if end == nil {
		return Outcome{}, err
	}
	if err != nil {
		return Outcome{Fence: fenceOf(end), Last: end.Trail.Last}, err
	}
	return disrupted(end), nil
}

// planDisruption is the engine and the request of a disruption of the node, as runs.Plan sets
// them up for a reboot: a resume of rec when it is unfinished. It allows disruption where the
// node's rollout does, the Cluster's narrowed by its MachinePool's, as a run of the node would; a
// resume keeps what rec recorded.
func planDisruption(env *Env, name string, rec *engine.Record) (*engine.Engine, engine.Request, error) {
	st := env.setup()
	e := &engine.Engine{
		Nodes: env.Nodes, Executor: env.Executor, Store: env.Disruption.Store(), Lease: env.Lease,
		Say: env.say, Warn: env.warn, Dial: env.Dial, Poll: env.Poll,
	}
	if st.Renews() {
		e.Renewer = runsetup.Renewer{Setup: st}
	}
	if env.Secrets != nil {
		e.TrustGeneration, e.Secrets, e.Trust = env.Secrets.TrustGeneration, env.SecretsName, st.CatchUpTrust()
	}
	req := engine.Request{
		Kind: engine.KindDisrupt, Nodes: []string{name}, All: env.Cluster.NodeNames(), Timeout: env.Timeout,
		Command: "chalkos-controller", HandOver: func(ctx context.Context, node string) error { return handOver(ctx, env, node) },
	}
	if fc := env.Cluster.Fleet(); fc != nil {
		req.AllowDisruption = fc.RolloutOf([]string{name}).AllowDisruption
	}
	if rec.Unfinished() {
		req.Resume, req.AllowDisruption = rec, rec.Inputs.AllowDisruption
		if t := rec.Inputs.Timeout; t != "" {
			d, err := time.ParseDuration(t)
			if err != nil {
				return nil, req, fmt.Errorf("run %s recorded the timeout %q: %w", rec.ID, t, err)
			}
			req.Timeout = d
		}
	}
	return e, req, nil
}

// DisruptionHint adds to the engine's refusal for a disruptive gate how a controller user allows
// the disruption: a pool with a rollout of its own allows it only where it says so too.
func DisruptionHint(err error) error {
	if _, ok := errors.AsType[*engine.DisruptionError](err); ok {
		return fmt.Errorf("%w; set spec.rollout.allowDisruption on the Cluster, and on a MachinePool of the nodes that sets a rollout, to go ahead", err)
	}
	return err
}

// leftHeld reports whether rec is a run that may have left its node held: one that was running
// when its executor stopped, or one that ended with the node held or handed over.
func leftHeld(rec *engine.Record) bool {
	if !rec.Unfinished() {
		return false
	}
	if rec.State == engine.Running {
		return true
	}
	for _, st := range rec.Plan {
		for _, nr := range st.Nodes {
			if nr != nil && (nr.Held || nr.State == engine.HandedOver) {
				return true
			}
		}
	}
	return false
}

// disrupted is the outcome of the disruption run rec that succeeded.
func disrupted(rec *engine.Record) Outcome {
	out := Outcome{Phase: v1.OperationSucceeded, Reason: ReasonDone, Message: "the node came back and was released",
		Fence: fenceOf(rec), Last: rec.Trail.Last}
	if rec.Reason == engine.ReasonNotHandedOver {
		out.Reason, out.Message = ReasonCancelled, "the request cleared before approval; the node was released without an interruption"
	}
	return out
}

// fenceOf is the token rec took, as prod/43; "" for none.
func fenceOf(rec *engine.Record) string {
	if rec.Fence.Generation == 0 {
		return ""
	}
	return rec.Fence.String()
}

// handOver approves the disruption, unless it was approved before a resume, and waits until the
// request cleared, warning once when it stays approved longer than env.Overdue; then it marks the
// node returning. A request gone before approval hands over nothing. A disruption whose request
// cleared before a resume returns at once, so the engine goes on to wait for the node.
func handOver(ctx context.Context, env *Env, node string) error {
	d := env.Disruption
	approved, returned, err := d.State(ctx)
	if err != nil || !returned.IsZero() {
		return err
	}
	if approved.IsZero() {
		reason, err := d.Requested(ctx)
		if err != nil {
			return err
		}
		if reason == "" {
			return engine.ErrNotHandedOver
		}
		if err := d.Approve(ctx, reason); err != nil {
			return err
		}
		env.say("%s: handed over: %s", node, reason)
		approved = time.Now()
	}
	warned := false
	for {
		reason, err := d.Requested(ctx)
		if err != nil {
			return err
		}
		if reason == "" {
			env.say("%s: the request cleared; the controller waits for the node to come back", node)
			return d.Returned(ctx)
		}
		if since := time.Since(approved); !warned && env.Overdue > 0 && since >= env.Overdue {
			warned = true
			if err := d.Overdue(ctx, since); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(env.Poll):
		}
	}
}
