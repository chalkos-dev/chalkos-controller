package runs

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/client"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/sdk/bringup"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	"github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	"github.com/chalkos-dev/chalkos/pkg/sdk/runsetup"
	"github.com/chalkos-dev/chalkos/pkg/storage"
)

// Command is the command recorded in the runs that the controller starts.
const Command = "chalkos-controller"

// Env is what a job needs to run: the cluster's documents and nodes, its secrets store, its run
// store and its Lease. The controller builds one per job from the cluster's namespace. Tests build
// one from simulated nodes.
type Env struct {
	Cluster *deliver.Cluster
	Nodes   flavor.Nodes
	// Dial opens a new connection to an installed node, like the engine's Dial.
	Dial func(ctx context.Context, node string) (*client.Conn, error)
	// Secrets is the content of the cluster's secrets store. If it is nil, the run does no
	// bring-up, renews no certificate and runs no pending revocation. SecretsName is the store's
	// name in messages.
	Secrets     *clustersecrets.Secrets
	SecretsName string
	// UpdateSecrets reads the store, applies change and writes the result. If change reports false,
	// it writes nothing. After a conflict with another writer it starts again. It returns what it
	// wrote or, without a write, what it read.
	//
	// A bring-up with Secrets refuses to start if UpdateSecrets is nil, because the bootstrap must
	// be recorded. Pending revocations that succeed then also stay in the store.
	UpdateSecrets func(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error)
	Store         engine.Store
	Lease         engine.Lease
	// Executor is the run's name on the nodes and in its record. It starts with ExecutorPrefix.
	Executor string
	// Rollout is the rollout of the job's nodes, from fleet.Cluster.RolloutOf.
	Rollout fleet.NodesRollout
	// Poll is the time between two checks of a node the run waits for. Zero means the engine's
	// default.
	Poll time.Duration
	// Say and Warn are called with the run's output lines. They may be nil.
	Say, Warn func(format string, args ...any)
	// Front, if set, replaces deliver.Front as the front end of a delivery. Tests use it.
	Front engine.FrontEnd
	// OnJoined is optional. A bring-up calls it for each node that has joined, including the node
	// that bootstrapped the cluster.
	OnJoined func(ctx context.Context, node string)
	// Await are nodes that already have materials. A bring-up waits until they have joined and
	// reports them through OnJoined. This covers a replacement whose report was lost when a
	// bring-up stopped.
	Await []string
}

func (env Env) say(format string, args ...any) {
	if env.Say != nil {
		env.Say(format, args...)
	}
}

func (env Env) warn(format string, args ...any) {
	if env.Warn != nil {
		env.Warn(format, args...)
	}
}

// output passes the lines and warnings of the SDK's front ends to the job. Diffs are left out.
func (env Env) output() deliver.Output { return deliver.Output{Say: env.say, Warn: env.warn} }

// setup returns the job's run setup, like chalkctl's. Pending revocations that succeed are removed
// from the store through UpdateSecrets.
func (env Env) setup() *runsetup.Setup {
	st := &runsetup.Setup{
		Nodes: env.Nodes, Cluster: env.Cluster, Secrets: env.Secrets, SecretsName: env.SecretsName,
		Executor: env.Executor, Output: runsetup.Output{Say: env.say, Note: env.say, Warn: env.warn},
	}
	if env.Secrets != nil && env.UpdateSecrets != nil {
		st.ClearPending = func(ctx context.Context, names []string) error {
			return env.update(ctx, func(s *clustersecrets.Secrets) (bool, error) {
				changed := false
				for _, n := range names {
					changed = s.ClearPending(n) || changed
				}
				return changed, nil
			})
		}
	}
	return st
}

// update changes the secrets store through UpdateSecrets, even if the run's context has ended. It
// keeps the result in Secrets, because the materials of later nodes are made from it.
func (env Env) update(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) error {
	s, err := env.UpdateSecrets(context.WithoutCancel(ctx), change)
	if err != nil {
		return err
	}
	*env.Secrets = s
	return nil
}

// fallback returns the secret for the fallback keyslot of a node's new encrypted volumes. Like in
// chalkctl, this is the node's recovery key, which is derived from the secrets store. It refuses a
// password, because the controller has nobody to ask for one.
func (env Env) fallback(_ context.Context, node, fallback string) (string, error) {
	switch fallback {
	case storage.FallbackRecoveryKey:
		if env.Secrets == nil {
			return "", fmt.Errorf("%s: the config adds an encrypted volume that unlocks with the node's recovery key, which only the secrets store gives, and the cluster has none", node)
		}
		return clustersecrets.RecoveryKey(env.Secrets.RecoverySecret, node)
	case storage.FallbackPassword:
		return "", fmt.Errorf("%s: the config adds an encrypted volume whose fallback is a password, which the controller cannot ask for; deliver it with chalkctl", node)
	case storage.FallbackNone:
		return "", nil
	}
	return "", fmt.Errorf("%s: the config adds an encrypted volume with the unknown fallback %q", node, fallback)
}

// BringUp brings the cluster up before a delivery, like chalkctl config apply: it bootstraps the
// cluster unless the secrets store says that already happened, and lets the remaining nodes join.
// It takes a token over all nodes, so it needs to reach every one of them.
//
// It does nothing for a cluster without a secrets store or a bootstrap. If the bundle of the images
// cannot be read, it only warns, because the run that follows reports the exact problem. It does
// not call any node after the Lease has lapsed, or when it could not record the bootstrap because
// UpdateSecrets is missing.
func BringUp(ctx context.Context, env Env) error {
	if env.Lease != nil {
		if err := env.Lease.Check(time.Now().Round(0)); err != nil {
			return err
		}
	}
	if env.Secrets != nil && env.UpdateSecrets == nil {
		return errors.New("nothing writes the secrets store back, so the bootstrap could not be recorded")
	}
	err := bringup.Cluster{
		Setup: env.setup(), Poll: env.Poll, OnJoined: env.OnJoined, Await: env.Await,
		Record: func(ctx context.Context, id string) error {
			return env.update(ctx, func(s *clustersecrets.Secrets) (bool, error) {
				if i := s.Initialized; i != nil && i.ID == id {
					return false, nil
				}
				return true, s.SetInitialized(id, time.Now())
			})
		},
	}.Run(ctx, env.Store)
	if errors.Is(err, bringup.ErrNoBundle) {
		env.warn("%v", err)
		return nil
	}
	return err
}

// Planned is a planned job, with its engine and the record from Plan. Drive starts it, or resumes
// it if Resume is true.
type Planned struct {
	Engine *engine.Engine
	Record *engine.Record
	Resume bool
	close  func()
}

// Close releases what planning opened, for example the images of an upgrade.
func (p *Planned) Close() {
	if p.close != nil {
		p.close()
	}
}

// Plan plans the job's delivery or upgrade, like chalkctl. A new run uses the job's nodes and the
// rollout. A resumed run uses the inputs from its record.
func Plan(ctx context.Context, env Env, job Job) (*Planned, error) {
	st := env.setup()
	e := &engine.Engine{
		Nodes: env.Nodes, Executor: env.Executor, Store: env.Store, Lease: env.Lease,
		Say: env.say, Warn: env.warn, Dial: env.Dial, Poll: env.Poll,
	}
	if st.Renews() {
		e.Renewer = runsetup.Renewer{Setup: st}
	}
	if env.Secrets != nil {
		e.TrustGeneration, e.Secrets, e.Trust = env.Secrets.TrustGeneration, env.SecretsName, st.CatchUpTrust()
	}
	req := engine.Request{
		Kind: job.Kind, All: job.All, MaxUnavailable: env.Rollout.MaxUnavailable,
		AllowDisruption: env.Rollout.AllowDisruption, Try: env.Rollout.Trial, Command: Command, Resume: job.Resume,
	}
	if r := job.Resume; r != nil {
		if err := resumed(&req, r); err != nil {
			return nil, err
		}
	}
	switch job.Kind {
	case engine.KindDeliver:
		return planDelivery(ctx, env, job, e, req)
	case engine.KindUpgrade:
		req.Try = 0
		return planUpgrade(ctx, env, job, e, req)
	}
	return nil, fmt.Errorf("the controller runs no %q run", job.Kind)
}

// resumed copies the inputs recorded in the run r to req, like chalkctl's --resume.
func resumed(req *engine.Request, r *engine.Record) error {
	in := r.Inputs
	req.Until, req.MaxUnavailable, req.Options = in.Until, max(in.MaxUnavailable, 1), in.Options
	req.AllowDisruption, req.Set, req.AllowDegraded = in.AllowDisruption, in.Set, in.AllowDegraded
	req.Try, req.MaxPause = 0, 0
	for _, d := range []struct {
		value string
		into  *time.Duration
		what  string
	}{{in.Try, &req.Try, "trial"}, {in.MaxPause, &req.MaxPause, "maximum pause"}, {in.Timeout, &req.Timeout, "timeout"}} {
		if d.value == "" {
			continue
		}
		v, err := time.ParseDuration(d.value)
		if err != nil {
			return fmt.Errorf("run %s recorded the %s %q: %w", r.ID, d.what, d.value, err)
		}
		*d.into = v
	}
	return nil
}

// planDelivery plans to deliver the config to the job's nodes, like chalkctl config apply without
// node names. Nodes that already run it are skipped.
func planDelivery(ctx context.Context, env Env, job Job, e *engine.Engine, req engine.Request) (*Planned, error) {
	nodes := job.Nodes
	if job.Resume != nil {
		nodes = job.Resume.Inputs.Nodes
	}
	req.Nodes, req.Named = nodes, nodes
	front := env.Front
	var df *deliver.Front
	if front == nil {
		df = &deliver.Front{
			Cluster: env.Cluster, Secrets: env.Secrets, Output: env.output(), Fallback: env.fallback,
			Options: deliver.Options{Try: req.Try},
		}
		front = df
	}
	e.FrontEnd = front
	rec, err := e.Plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if df != nil {
		df.Options.Ordered, df.Options.Patches = e.Ordered(), e.Patches
	}
	return &Planned{Engine: e, Record: rec, Resume: job.Resume != nil}, nil
}

// planUpgrade plans an upgrade of the job's nodes, like chalkctl upgrade without --image. The nodes
// pull their pools' images from the registry and get the config from the cluster's documents.
func planUpgrade(ctx context.Context, env Env, job Job, e *engine.Engine, req engine.Request) (*Planned, error) {
	u := &deliver.Upgrade{
		Live:    &deliver.Front{Cluster: env.Cluster, Secrets: env.Secrets, Output: env.output(), Fallback: env.fallback},
		Cluster: env.Cluster, Engine: e, Nodes: env.Nodes, Output: env.output(),
		Fallback: env.fallback, Role: pki.RoleAdmin,
	}
	e.FrontEnd, u.Live.Options.Patches = u, e.Patches
	p := &Planned{Engine: e, Resume: job.Resume != nil, close: u.Close}
	nodes, observed, err := u.Find(ctx, nil, job.Nodes)
	if err != nil {
		p.Close()
		return nil, err
	}
	images := u.Images()
	req.Nodes, req.Observed, req.Images = nodes, observed, map[string]engine.Image{}
	for _, name := range slices.Sorted(maps.Keys(images)) {
		img := images[name]
		// Check this first, so no node is drained for or sent an image that declares a material
		// missing from the store.
		warnings, err := deliver.CheckDeclared(env.Cluster, env.Secrets, img.Label(), img.Contract())
		for _, w := range warnings {
			env.warn("%s", w)
		}
		if err != nil {
			p.Close()
			return nil, err
		}
		req.Images[name] = img
	}
	if p.Record, err = e.Plan(ctx, req); err != nil {
		p.Close()
		return nil, err
	}
	for _, check := range []func(context.Context) error{
		func(ctx context.Context) error { return u.ChooseConfig(ctx, false) },
		u.ShowsConfig, u.CheckChanges, u.Fallbacks,
	} {
		if err := check(ctx); err != nil {
			p.Close()
			return nil, err
		}
	}
	return p, nil
}

// runPending runs the cluster's pending revocations with a token over every node. A run does the
// same after it has taken its own token.
func runPending(ctx context.Context, env Env, job Job) error {
	st := env.setup()
	ctx, _, err := st.Fence(ctx, env.Store, job.All, job.All)
	if err != nil {
		return err
	}
	st.RunPending(ctx)
	return nil
}

// renew gives each of the job's nodes a new node certificate, like chalkctl node renew. It uses a
// token above the fence of every node. If one node fails, it continues with the others.
func renew(ctx context.Context, env Env, job Job) error {
	st := env.setup()
	ctx, _, err := st.Fence(ctx, env.Store, job.All, nil)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range job.Nodes {
		if _, err := st.RenewNode(ctx, n); err != nil {
			errs = append(errs, err)
			continue
		}
		env.say("%s: renewed its node certificate", n)
	}
	return errors.Join(errs...)
}

// Drive starts or resumes the planned run and returns its final record. It takes a new token over
// every node of the cluster and runs the pending revocations first. If ctx has a Stopper, that can
// stop the run at its next safe point.
func Drive(ctx context.Context, env Env, p *Planned) (*engine.Record, error) {
	defer p.Close()
	e := p.Engine
	var (
		taken engine.Taken
		err   error
	)
	if p.Resume {
		ctx, taken, err = e.Resume(ctx, p.Record)
	} else {
		ctx, taken, err = e.Start(ctx, p.Record)
	}
	if err != nil {
		return e.Record(), err
	}
	env.setup().Started(ctx, taken, e.TrustGeneration)
	err = e.Run(ctx)
	return e.Record(), err
}

// Execute runs the job and returns the final run record, or nil if the job was only a bring-up or
// maintenance.
//
// A new delivery, and a job without a kind, bring the cluster up first. Upgrades and resumes do
// not, because the bring-up reaches every node and one that is down would fail them. A maintenance
// job takes its own token.
func Execute(ctx context.Context, env Env, job Job) (*engine.Record, error) {
	switch job.Kind {
	case KindRevocations:
		return nil, runPending(ctx, env, job)
	case KindRenew:
		return nil, renew(ctx, env, job)
	}
	if job.Resume == nil && (job.Kind == "" || job.Kind == engine.KindDeliver) {
		if err := BringUp(ctx, env); err != nil {
			return nil, fmt.Errorf("bring-up: %w", err)
		}
	}
	if job.Kind == "" {
		return nil, nil
	}
	p, err := Plan(ctx, env, job)
	if err != nil {
		return nil, err
	}
	return Drive(ctx, env, p)
}
