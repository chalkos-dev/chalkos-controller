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

// Command is what a run's record names as the command that started it.
const Command = "chalkos-controller"

// Env is what a job runs with: the cluster's documents and nodes, its secrets store, the
// store of its run record and its Lease. The controller builds one per job from the cluster's
// namespace; tests build one of simulated nodes.
type Env struct {
	Cluster *deliver.Cluster
	Nodes   flavor.Nodes
	// Dial connects to an installed node anew, as the engine's Dial.
	Dial func(ctx context.Context, node string) (*client.Conn, error)
	// Secrets is the cluster's secrets store, nil without one: the run then brings nothing up,
	// renews no certificate and runs no pending revocation. SecretsName names it in messages.
	Secrets     *clustersecrets.Secrets
	SecretsName string
	// UpdateSecrets reads the store again, has change change it and writes it, again after another
	// writer's conflict, and returns what it wrote, or what it read when change reported no
	// change. A bring-up with Secrets refuses to start without it, as the bootstrap must be
	// recorded; without it, the pending revocations that succeed stay in the store.
	UpdateSecrets func(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error)
	Store         engine.Store
	Lease         engine.Lease
	// Executor names the run on the nodes and in its record; it starts with ExecutorPrefix.
	Executor string
	// Rollout is the rollout of the job's nodes, as fleet.Cluster.RolloutOf gives it.
	Rollout fleet.NodesRollout
	// Poll is the time between two looks at a node waited for; the engine's default when zero.
	Poll time.Duration
	// Say and Warn hear the run's lines; nil drops them.
	Say, Warn func(format string, args ...any)
	// Front, when set, is a delivery's front end in place of deliver.Front, as a test's.
	Front engine.FrontEnd
	// OnJoined, when set, hears each node a bring-up found joined, and the node that bootstrapped
	// the cluster.
	OnJoined func(ctx context.Context, node string)
	// Await are nodes that hold materials already, whose joined a bring-up waits for and reports
	// through OnJoined, as a replacement whose report a stopped bring-up lost.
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

// output is what the SDK's front ends say: lines and warnings, no diffs.
func (env Env) output() deliver.Output { return deliver.Output{Say: env.say, Warn: env.warn} }

// setup is the job's run setup, as chalkctl's: pending revocations that succeed leave the store
// through UpdateSecrets.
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

// update changes the secrets store through UpdateSecrets, after the run's context ended too, and
// keeps what it wrote in Secrets, which the materials of the nodes that come later are cut from.
func (env Env) update(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) error {
	s, err := env.UpdateSecrets(context.WithoutCancel(ctx), change)
	if err != nil {
		return err
	}
	*env.Secrets = s
	return nil
}

// fallback gives the secret a delivery enrolls as the fallback keyslot of a node's new encrypted
// volumes, as chalkctl does: the node's recovery key, derived from the secrets store. A password
// is refused, as the controller has nobody to ask for it.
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

// BringUp brings the cluster up as chalkctl config apply does before it delivers: the bootstrap
// unless the secrets store records it, and the joins of the nodes that have not joined, under a
// token over every node of the cluster, which it reaches each time, initialized or not. A cluster
// without a secrets store and one whose images declare no bootstrap are left alone; one whose
// images' bundle cannot be read too, with a warning, as the run that follows names what is wrong
// with each image. It calls no node once the Lease lapsed, nor with a secrets store but no
// UpdateSecrets to record the bootstrap in.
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

// Planned is a job planned: its engine and the record Plan made, which Drive starts, or resumes
// when Resume is set.
type Planned struct {
	Engine *engine.Engine
	Record *engine.Record
	Resume bool
	close  func()
}

// Close releases what planning opened, as an upgrade's images.
func (p *Planned) Close() {
	if p.close != nil {
		p.close()
	}
}

// Plan plans the job's delivery or upgrade as chalkctl does: a new run with the job's nodes and
// the rollout, or a resume with the inputs its record kept.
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

// resumed puts into req the inputs the run r recorded, as chalkctl's --resume takes them.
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

// planDelivery plans a delivery of the cluster documents' config to the job's nodes, as chalkctl
// config apply without a node named: nodes that run it already are left alone.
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

// planUpgrade plans an upgrade of the job's nodes to their pools' images, which they pull from
// the registry, with the cluster documents' config, as chalkctl upgrade without --image.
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
		// No node is drained or sent an image that declares a material the store lacks.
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

// runPending runs the cluster's pending revocations under a token over every node, as a run
// does after it took its own.
func runPending(ctx context.Context, env Env, job Job) error {
	st := env.setup()
	ctx, _, err := st.Fence(ctx, env.Store, job.All, job.All)
	if err != nil {
		return err
	}
	st.RunPending(ctx)
	return nil
}

// renew gives each of the job's nodes a new node certificate under a token above every node's
// fence, as chalkctl node renew does; a node that fails leaves the others to go on.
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

// Drive starts the planned run, or resumes it, under a new token over every node of the cluster,
// runs the cluster's pending revocations under it, and runs it to its end. A Stopper ctx carries
// stops it at its next safe point. It returns the run's record as it ended.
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

// Execute runs the job: the delivery or upgrade it names, and before a new delivery or for a job
// of no kind the cluster's bring-up, as chalkctl config apply does. An upgrade and a resume do not
// bring the cluster up, as chalkctl upgrade and config apply --resume do not: the bring-up reaches
// every node, and a node that is down would fail them. A maintenance job runs alone, under a token
// of its own. It returns the run's record as it ended; nil for a bring-up or maintenance alone.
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
