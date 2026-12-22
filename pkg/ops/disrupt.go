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

// DisruptionOp gives a DisruptionStore access to the Operation's status.disruption.
type DisruptionOp interface {
	// Disruption reads status.disruption without a cache. It returns nil if there is none.
	Disruption(ctx context.Context) (*v1.OperationDisruption, error)
	// UpdateDisruption changes status.disruption with change. Each attempt reads the status again
	// first. If change returns an error, nothing is written.
	UpdateDisruption(ctx context.Context, change func(*v1.OperationDisruption) error) error
}

// DisruptionStore is an engine.Store that keeps its record in an Operation's
// status.disruption.record. Like the cluster's RunStore, it uses optimistic versions, here in
// status.disruption.version. It also copies every fence it saves to the cluster's record. That
// record must have the last token any executor took, because the cluster's next run takes a higher
// one.
type DisruptionStore struct {
	Op      DisruptionOp
	Cluster engine.Store
	// OnTrail is called with each trail entry. It may be nil.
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

// disruptionRecord returns the record in d and its version, or nil and "" if there is none.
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

// Save writes rec to status.disruption and raises the fence in the cluster's record. If the stored
// record is no longer at version, it returns an error that wraps engine.ErrConflict.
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

// raise saves f as the fence of the cluster's record if it is newer. After a conflict with another
// writer it tries once more.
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

// Trail passes the entry to OnTrail.
func (s *DisruptionStore) Trail(_ context.Context, e engine.TrailEntry) error {
	if s.OnTrail != nil {
		s.OnTrail(e)
	}
	return nil
}

// Reasons why a disrupt Operation succeeds. Either the node was handed over, came back and was
// released, or the request cleared before the handover.
const (
	ReasonDone      = "Done"
	ReasonCancelled = "Cancelled"
)

// Disrupt holds the Operation's node for an interruption in place, as the disrupt request on its
// Machine asks. It releases the node once the request has cleared and the node is back.
//
// If the Machine has no request when the Operation first starts, Disrupt refuses. The
// infrastructure ends a disruption by clearing the request, so an Operation made by hand has
// nothing to approve. If the request is gone on a retry, the Operation is cancelled, unless an
// earlier attempt left the node held. In that case the run resumes and releases the node.
//
// Disrupt resumes an unfinished run from the Operation's status. After a restart, the node is not
// held twice and a handover is not forgotten. This also works if the controller stopped after it
// showed the approval on the Machine but before it recorded it in the Operation.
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
		// The run ended, but the Operation's status does not say so yet.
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
	// An earlier attempt may have shown the approval on the Machine and stopped before it recorded
	// it in status.disruption. The infrastructure may have acted on it and cleared the request
	// since then. The resumed run must therefore wait for the node before it releases it.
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

// planDisruption returns the engine and the request for a disruption of the node, set up like
// runs.Plan does for a reboot. If rec is unfinished, the request resumes it with the inputs rec
// recorded. Otherwise the node's rollout decides whether disruption is allowed. That is the
// Cluster's rollout, narrowed by the MachinePool's.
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

// DisruptionHint adds to the engine's error for a disruptive gate how to allow the disruption in
// the controller. A pool with its own rollout must allow it too.
func DisruptionHint(err error) error {
	if _, ok := errors.AsType[*engine.DisruptionError](err); ok {
		return fmt.Errorf("%w; set spec.rollout.allowDisruption on the Cluster, and on a MachinePool of the nodes that sets a rollout, to go ahead", err)
	}
	return err
}

// leftHeld reports whether the unfinished run rec may have left its node held. That is the case if
// it was running when its executor stopped, or if it stopped with the node held or handed over.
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

// disrupted returns the outcome of rec, a disruption run that succeeded.
func disrupted(rec *engine.Record) Outcome {
	out := Outcome{Phase: v1.OperationSucceeded, Reason: ReasonDone, Message: "the node came back and was released",
		Fence: fenceOf(rec), Last: rec.Trail.Last}
	if rec.Reason == engine.ReasonNotHandedOver {
		out.Reason, out.Message = ReasonCancelled, "the request cleared before approval; the node was released without an interruption"
	}
	return out
}

// fenceOf returns the token of rec, for example prod/43, or "" if it has none.
func fenceOf(rec *engine.Record) string {
	if rec.Fence.Generation == 0 {
		return ""
	}
	return rec.Fence.String()
}

// handOver approves the disruption, waits until the request clears and then marks the node as
// returning. It warns once if the disruption stays approved for longer than env.Overdue. If the
// request is gone before the approval, it returns engine.ErrNotHandedOver.
//
// After a resume it does not approve again. If the request had already cleared before the resume,
// it returns at once, and the engine goes on to wait for the node.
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
