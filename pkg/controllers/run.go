package controllers

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/events"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	chalkclient "github.com/chalkos-dev/chalkos/pkg/client"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
	"github.com/chalkos-dev/chalkos/pkg/sdk/runsetup"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"

	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
	"github.com/chalkos-dev/chalkos-controller/pkg/secretstore"
)

// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=clusters/status;machines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Runner executes the jobs the Cluster reconciler starts: it takes the cluster's Lease and keeps
// it while the job runs, builds the job's environment from the namespace, and runs it with
// runs.Execute. The run's record goes into the Cluster's status.run, each node's place into its
// Machine's status.update, the run's trail into the log, and the run's start and end into Events
// of the Cluster.
type Runner struct {
	Client client.Client
	// Reader reads the Cluster, the secrets store and Secret sources past the cache: the manager's
	// API reader.
	Reader   client.Reader
	Recorder events.EventRecorder
	// Executor names the controller in runs and on the Lease, as controller/<pod>.
	Executor string
	// LeaseDuration is how long the Lease holds after each renewal.
	LeaseDuration time.Duration
	// Poll is the time between two looks of a run at a node it waits for.
	Poll time.Duration
}

// notStarted is the Runner's error of a job that failed before the engine saved a record of its
// run, such as one refused on a degraded cluster: the Cluster reconciler waits before it tries
// again. Its message is redacted.
type notStarted struct {
	err error
	msg string
}

func (e *notStarted) Error() string { return e.msg }
func (e *notStarted) Unwrap() error { return e.err }

// Execute runs the job on the cluster key under the cluster's Lease. A Lease another executor
// holds fails with an *enginekube.HeldError, before anything is read.
func (x *Runner) Execute(ctx context.Context, key client.ObjectKey, job runs.Job) error {
	log := ctrl.LoggerFrom(ctx).WithValues("cluster", key.String())
	var c v1.Cluster
	if err := x.Reader.Get(ctx, key, &c); err != nil {
		if err = client.IgnoreNotFound(err); err != nil {
			return &notStarted{err: err, msg: err.Error()}
		}
		return nil
	}
	lease := &enginekube.Lease{Client: x.Client, Key: client.ObjectKey{Namespace: key.Namespace, Name: enginekube.LeaseName(key.Name)},
		Holder: x.Executor, Duration: x.LeaseDuration}
	// A Lease another executor holds is tried again after the Cluster reconciler's LeaseRetry;
	// any other failure waits as a job that failed to start.
	var held *enginekube.HeldError
	if err := lease.Acquire(ctx); errors.As(err, &held) {
		return err
	} else if err != nil {
		return &notStarted{err: err, msg: err.Error()}
	}
	ctx, keep := lease.Keep(ctx)
	defer func() {
		keep()
		if err := lease.Release(ctx); err != nil {
			log.Error(err, "release the cluster's Lease")
		}
	}()
	// saved is set once the run's record is saved: a job that ends without one failed to start.
	var saved atomic.Bool
	env, redact, err := x.env(ctx, &c, job, lease, &saved, log)
	if err != nil {
		msg := redact(err.Error())
		x.Recorder.Eventf(&c, nil, corev1.EventTypeWarning, "RunNotStarted", "Run", "%s", msg)
		return &notStarted{err: err, msg: msg}
	}
	switch {
	case job.Resume != nil:
		x.Recorder.Eventf(&c, nil, corev1.EventTypeNormal, "RunResumed", "Run", "resuming run %s (%s) of %d nodes", job.Resume.ID, job.Kind, len(job.Resume.Inputs.Nodes))
	case job.Kind == "":
		x.Recorder.Eventf(&c, nil, corev1.EventTypeNormal, "RunStarted", "Run", "bringing the cluster up")
	default:
		x.Recorder.Eventf(&c, nil, corev1.EventTypeNormal, "RunStarted", "Run", "%s of %d nodes", job.Kind, len(job.Nodes))
	}
	rec, err := runs.Execute(ctx, env, job)
	x.ended(&c, rec, err, redact)
	if err != nil && !saved.Load() {
		return &notStarted{err: err, msg: redact(err.Error())}
	}
	return err
}

// ended records the run's end as an Event of the Cluster, redacted.
func (x *Runner) ended(c *v1.Cluster, rec *engine.Record, err error, redact func(string) string) {
	warn := func(reason, format string, args ...any) {
		x.Recorder.Eventf(c, nil, corev1.EventTypeWarning, reason, "Run", "%s", redact(fmt.Sprintf(format, args...)))
	}
	switch {
	case rec == nil && err == nil:
		x.Recorder.Eventf(c, nil, corev1.EventTypeNormal, "RunSucceeded", "Run", "the cluster is brought up")
	case rec == nil || rec.ID == "":
		warn("RunFailed", "%v", err)
	case rec.State == engine.Succeeded:
		x.Recorder.Eventf(c, nil, corev1.EventTypeNormal, "RunSucceeded", "Run", "run %s succeeded", rec.ID)
	case rec.State == engine.Stopped:
		x.Recorder.Eventf(c, nil, corev1.EventTypeNormal, "RunStopped", "Run", "%s", redact(fmt.Sprintf("run %s stopped at a safe point (%s)", rec.ID, rec.Reason)))
	case rec.State == engine.FencedOut:
		warn("RunFenced", "run %s was fenced out: a node accepted the newer token %s", rec.ID, rec.Reason)
	case rec.State == engine.RolledBack:
		warn("RunRolledBack", "run %s ended with its trial rolled back: %v", rec.ID, err)
	default:
		warn("RunFailed", "run %s %s: %v", rec.ID, rec.State, err)
	}
}

// env is the job's environment: the namespace's fleet, the cluster's nodes at their Machines'
// addresses reached with admin certificates of the store's OS CA, the secrets store with its
// write-back, the run store on the Cluster's status and the Lease. saved is set once the store
// saves a record of a run. redact removes the values of the cluster's Secret documents from a
// line.
func (x *Runner) env(ctx context.Context, c *v1.Cluster, job runs.Job, lease *enginekube.Lease, saved *atomic.Bool, log logr.Logger) (runs.Env, func(string) string, error) {
	none := func(s string) string { return s }
	objs, err := kube.List(ctx, x.Client, c.Namespace)
	if err != nil {
		return runs.Env{}, none, err
	}
	if len(objs.Fleets) != 1 {
		return runs.Env{}, none, fmt.Errorf("the namespace holds %d Fleets; a namespace holds exactly one", len(objs.Fleets))
	}
	f := &objs.Fleets[0]
	if unpinned := pinned(&objs); len(unpinned) > 0 {
		return runs.Env{}, none, fmt.Errorf("the images %s are pinned to no digest", strings.Join(unpinned, ", "))
	}
	set, err := objs.Build(ctx, fleet.Options{})
	if err != nil {
		return runs.Env{}, none, fmt.Errorf("the namespace's objects build no fleet: %w", err)
	}
	fc, err := set.Cluster(c.Name)
	if err != nil {
		return runs.Env{}, none, err
	}
	dc := deliver.NewCluster(set, fc, nil, secretsourcekube.New(ctx, x.Reader, c.Namespace))
	redact := redactor(dc)
	store, err := secretstore.Load(ctx, x.Reader, f)
	if err != nil {
		return runs.Env{}, redact, err
	}
	// A cluster whose fleet documents list a retired name runs nothing, as with chalkctl.
	if err := deliver.RetiredListed(dc, store.Secrets); err != nil {
		return runs.Env{}, redact, err
	}
	secrets := store.Secrets
	certs := &adminCerts{secrets: store.Secrets}
	dial := func(ctx context.Context, name string) (*chalkclient.Conn, error) {
		p := fc.Pool(name)
		if p == nil || p.Spec.Machines[name].Address == "" {
			return nil, fmt.Errorf("%s has no address", name)
		}
		cert, err := certs.get()
		if err != nil {
			return nil, err
		}
		conn, _, err := sdk.DialInstalled(ctx, p.Spec.Machines[name].Address, store.Secrets, c.Name, name, cert)
		return conn, err
	}
	ns := c.Namespace
	env := runs.Env{
		Cluster: dc, Nodes: runsetup.Nodes{Of: dc, Check: dc.Node, Dial: dial}, Dial: dial,
		Secrets: &secrets, SecretsName: store.Name(), UpdateSecrets: x.updateSecrets(f),
		Store: &enginekube.RunStore{
			Client: x.Client, Reader: x.Reader, Key: client.ObjectKeyFromObject(c), Target: job.Target, Redact: redact,
			OnTrail: func(e engine.TrailEntry) { log.Info(e.Line, "node", e.Node, "step", e.Step) },
			// The record OnSave hears is redacted, so no Secret value reaches a Machine's status.
			OnSave: func(ctx context.Context, rec *engine.Record) {
				if rec.ID != "" {
					saved.Store(true)
				}
				x.machineUpdates(ctx, ns, rec, log)
			},
		},
		Lease: lease, Executor: x.Executor, Rollout: fc.RolloutOf(job.Nodes), Poll: x.Poll,
		Say:  func(format string, args ...any) { log.Info(redact(fmt.Sprintf(format, args...))) },
		Warn: func(format string, args ...any) { log.Info(redact(fmt.Sprintf(format, args...)), "warning", true) },
	}
	return env, redact, nil
}

// redactor removes the values of the Secret documents of every node of the cluster from a line.
func redactor(dc *deliver.Cluster) func(string) string {
	var docs []config.Document
	for _, n := range dc.NodeNames() {
		if nc, err := dc.DesiredConfig(n); err == nil {
			docs = append(docs, nc.Documents...)
		}
	}
	return func(s string) string { return node.Scrub(s, docs) }
}

// updateSecrets is the job's write-back to f's secrets store: it reads the store again, changes
// it and saves it, again after another writer's conflict.
func (x *Runner) updateSecrets(f *v1.Fleet) func(context.Context, func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error) {
	return func(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error) {
		var out clustersecrets.Secrets
		err := retry.OnError(retry.DefaultRetry, func(err error) bool { return errors.Is(err, secretstore.ErrConflict) }, func() error {
			st, err := secretstore.Load(ctx, x.Reader, f)
			if err != nil {
				return err
			}
			next, err := st.Secrets.Clone()
			if err != nil {
				return err
			}
			changed, err := change(&next)
			if err != nil || !changed {
				out = st.Secrets
				return err
			}
			if err := st.Save(ctx, x.Client, next); err != nil {
				return err
			}
			out = st.Secrets
			return nil
		})
		return out, err
	}
}

// machineUpdates writes where each node of the run stands into its Machine's status.update, and
// the phase Updating while the run runs and changes it.
func (x *Runner) machineUpdates(ctx context.Context, ns string, rec *engine.Record, log logr.Logger) {
	for name, u := range runs.Updates(rec) {
		err := setMachineStatus(ctx, x.Client, client.ObjectKey{Namespace: ns, Name: name}, func(m *v1.Machine) {
			m.Status.Update = &u
			switch {
			case rec.State == engine.Running && runs.Active(u.State):
				m.Status.Phase = v1.MachineUpdating
			case m.Status.Phase == v1.MachineUpdating:
				m.Status.Phase = v1.MachineRunning
			}
		})
		if err != nil {
			log.Error(err, "write a Machine's update", "machine", name)
		}
	}
}

// updating reports whether the cluster's run changes the node whose place in it is u: the run is
// the cluster's last, it runs, and the node is part way through. A stopped or failed run may
// leave a node part way, which no run changes then.
func updating(u *v1.MachineUpdate, run *v1.ClusterRun) bool {
	return u != nil && run != nil && u.Run == run.ID && run.State == string(engine.Running) && runs.Active(u.State)
}

// adminCerts issues the run's admin certificates from the OS CA: a new one once the last is half
// through its validity, as a run may last longer than one.
type adminCerts struct {
	secrets clustersecrets.Secrets
	mu      sync.Mutex
	cert    *tls.Certificate
	issued  time.Time
}

func (a *adminCerts) get() (*tls.Certificate, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if a.cert != nil && now.Sub(a.issued) < sdk.AdminValidity/2 {
		return a.cert, nil
	}
	cert, err := sdk.AdminCertificate(a.secrets, node.ClientName, now)
	if err != nil {
		return nil, err
	}
	a.cert, a.issued = cert, now
	return cert, nil
}
