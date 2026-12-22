package controllers

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/config"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
	"github.com/chalkos-dev/chalkos/pkg/strs"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
	"github.com/chalkos-dev/chalkos-controller/pkg/runrecord"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;create;update;patch;delete
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=clusters/status;machines/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// ClientOptions are the options of the manager's client. Leases bypass the cache, for two reasons:
// the cache would watch every Lease in the cluster, including one per node, and Release could see
// an outdated copy of the Lease that was just taken.
func ClientOptions() client.Options {
	return client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&coordinationv1.Lease{}}}}
}

// Runner runs the jobs that the Cluster reconciler starts. It holds the cluster's Lease while a job
// runs, builds the job's environment from the namespace and runs it with runs.Execute.
//
// The run's record goes to the Cluster's status.run, the progress of each node to its Machine's
// status.update, and the trail to the log. Start and end are recorded as Events of the Cluster.
type Runner struct {
	Client client.Client
	// Reader is the manager's API reader, which bypasses the cache. It reads the Cluster, the
	// secrets store and Secret sources.
	Reader   client.Reader
	Recorder events.EventRecorder
	// Executor is the controller's name in runs and on the Lease, controller/<pod>.
	Executor string
	// LeaseDuration is how long the Lease is valid after each renewal.
	LeaseDuration time.Duration
	// Poll is how often a run checks a node that it waits for.
	Poll time.Duration
}

// notStarted is the error of a job that failed before the engine saved a record of its run, for
// example because the cluster is degraded. The Cluster reconciler waits before it tries again,
// unless the Cluster's spec has changed since the job's generation. The message is redacted.
type notStarted struct {
	err        error
	msg        string
	generation int64
}

func (e *notStarted) Error() string { return e.msg }
func (e *notStarted) Unwrap() error { return e.err }

// Execute runs the job on the cluster key under the cluster's Lease. If another executor holds the
// Lease, it returns an *enginekube.HeldError and does nothing.
func (x *Runner) Execute(ctx context.Context, key client.ObjectKey, job runs.Job) error {
	log := ctrl.LoggerFrom(ctx).WithValues("cluster", key.String())
	var c v1.Cluster
	if err := x.Reader.Get(ctx, key, &c); err != nil {
		if err = client.IgnoreNotFound(err); err != nil {
			return &notStarted{err: err, msg: err.Error(), generation: job.Generation}
		}
		return nil
	}
	lease := &enginekube.Lease{Client: x.Client, Key: client.ObjectKey{Namespace: key.Namespace, Name: enginekube.LeaseName(key.Name)},
		Holder: x.Executor, Duration: x.LeaseDuration}
	// If another executor holds the Lease, the Cluster reconciler tries again after LeaseRetry.
	// After any other failure it waits as for a job that failed to start.
	var held *enginekube.HeldError
	if err := lease.Acquire(ctx); errors.As(err, &held) {
		return err
	} else if err != nil {
		return &notStarted{err: err, msg: err.Error(), generation: job.Generation}
	}
	ctx, free := keepLease(ctx, lease, log)
	defer free()
	// saved is set when the run's record is saved. A job that fails without a record failed to
	// start.
	var saved atomic.Bool
	env, redact, err := x.env(ctx, &c, job, lease, &saved, log)
	if err != nil {
		msg := redact(err.Error())
		x.Recorder.Eventf(&c, nil, corev1.EventTypeWarning, "RunNotStarted", "Run", "%s", msg)
		return &notStarted{err: err, msg: msg, generation: job.Generation}
	}
	switch {
	case job.Resume != nil:
		nodes := runs.Updates(job.Resume)
		done := 0
		for _, u := range nodes {
			if u.State == string(engine.Done) {
				done++
			}
		}
		x.Recorder.Eventf(&c, nil, corev1.EventTypeNormal, "RunResumed", "Run", "resuming run %s (%s) of %s, %d done", job.Resume.ID, job.Kind, strs.Count(len(nodes), "node"), done)
	case job.Kind == "":
		x.Recorder.Eventf(&c, nil, corev1.EventTypeNormal, "RunStarted", "Run", "bringing the cluster up")
	case job.Kind == runs.KindRenew:
		x.Recorder.Eventf(&c, nil, corev1.EventTypeNormal, "RunStarted", "Run", "renewing the node certificates of %s", strs.And(job.Nodes))
	case job.Kind == runs.KindRevocations:
		x.Recorder.Eventf(&c, nil, corev1.EventTypeNormal, "RunStarted", "Run", "running the pending revocations")
	default:
		x.Recorder.Eventf(&c, nil, corev1.EventTypeNormal, "RunStarted", "Run", "%s of %d nodes", job.Kind, len(job.Nodes))
	}
	rec, err := runs.Execute(ctx, env, job)
	free()
	err = ops.DisruptionHint(err)
	x.ended(&c, job, rec, err, redact)
	if err != nil && !saved.Load() {
		return &notStarted{err: err, msg: redact(err.Error()), generation: job.Generation}
	}
	return err
}

// keepLease renews the job's Lease until the returned function is called, which releases it. A job
// should release the Lease before it records its end, so that whoever sees the end finds the Lease
// free. Calling the function again, for example with defer, does nothing. If the release fails,
// this is logged and the Lease expires on its own.
func keepLease(ctx context.Context, lease *enginekube.Lease, log logr.Logger) (context.Context, func()) {
	ctx, keep := lease.Keep(ctx)
	var once sync.Once
	return ctx, func() {
		once.Do(func() {
			keep()
			if err := lease.Release(ctx); err != nil {
				log.Error(err, "release the cluster's Lease")
			}
		})
	}
}

// ended records the end of the job's run as a redacted Event of the Cluster.
func (x *Runner) ended(c *v1.Cluster, job runs.Job, rec *engine.Record, err error, redact func(string) string) {
	warn := func(reason, format string, args ...any) {
		x.Recorder.Eventf(c, nil, corev1.EventTypeWarning, reason, "Run", "%s", redact(fmt.Sprintf(format, args...)))
	}
	switch {
	case err == nil && job.Kind == runs.KindRenew:
		x.Recorder.Eventf(c, nil, corev1.EventTypeNormal, "RunSucceeded", "Run", "renewed the node certificates of %s", strs.And(job.Nodes))
	case err == nil && job.Kind == runs.KindRevocations:
		x.Recorder.Eventf(c, nil, corev1.EventTypeNormal, "RunSucceeded", "Run", "ran the pending revocations")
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

// env returns the job's environment for the cluster c. saved is set when the store saves the record
// of a run. The returned function removes the values of the cluster's Secret documents from a line.
// It is also valid if env returns an error.
func (x *Runner) env(ctx context.Context, c *v1.Cluster, job runs.Job, lease *enginekube.Lease, saved *atomic.Bool, log logr.Logger) (runs.Env, func(string) string, error) {
	ce, err := loadCluster(ctx, x.Client, x.Reader, c)
	if err != nil {
		return runs.Env{}, ce.redact, err
	}
	redact := ce.redact
	// Like chalkctl, refuse to run if the cluster's documents list a retired name.
	if err := deliver.RetiredListed(ce.dc, ce.store.Secrets); err != nil {
		return runs.Env{}, redact, err
	}
	secrets := ce.store.Secrets
	ns := c.Namespace
	env := runs.Env{
		Cluster: ce.dc, Nodes: ce.nodes, Dial: ce.dial,
		Secrets: &secrets, SecretsName: ce.store.Name(),
		UpdateSecrets: func(ctx context.Context, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error) {
			return updateStore(ctx, x.Client, x.Reader, c, change)
		},
		Store: &enginekube.RunStore{
			Client: x.Client, Reader: runrecord.Reader{Reader: x.Reader}, Key: client.ObjectKeyFromObject(c), Target: job.Target, Redact: redact,
			// OnSave gets the redacted record, so no Secret value reaches a Machine's status.
			OnSave: func(ctx context.Context, rec *engine.Record) {
				if rec.ID != "" {
					saved.Store(true)
				}
				x.machineUpdates(ctx, ns, rec, log)
			},
		},
		Lease: lease, Executor: x.Executor, Rollout: ce.fc.RolloutOf(job.Nodes), Poll: x.Poll,
		// Say gets every line of the run, including those of the trail, which the record counts.
		Say:      func(format string, args ...any) { log.Info(redact(fmt.Sprintf(format, args...))) },
		Warn:     func(format string, args ...any) { log.Info(redact(fmt.Sprintf(format, args...)), "warning", true) },
		OnJoined: x.joined(c, log),
		Await:    job.Await,
	}
	return env, redact, nil
}

// joined returns a callback that sets the Joined condition on the Machine of a node that a bring-up
// of c has joined. When a member is replaced, the old one is only removed after its replacement has
// this condition.
func (x *Runner) joined(c *v1.Cluster, log logr.Logger) func(ctx context.Context, node string) {
	return func(ctx context.Context, node string) {
		key := client.ObjectKey{Namespace: c.Namespace, Name: node}
		if err := setMachineStatus(ctx, x.Client, key, func(m *v1.Machine) {
			condition(m, api.ConditionJoined, metav1.ConditionTrue, "Joined", "the node joined cluster "+c.Name)
		}); err != nil {
			log.Error(err, "set the Joined condition", "machine", node)
		}
	}
}

// redactor returns a function that removes the values of the Secret documents of all nodes of the
// cluster from a line.
func redactor(dc *deliver.Cluster) func(string) string {
	var docs []config.Document
	for _, n := range dc.NodeNames() {
		if nc, err := dc.DesiredConfig(n); err == nil {
			docs = append(docs, nc.Documents...)
		}
	}
	return func(s string) string { return node.Scrub(s, docs) }
}

// machineUpdates writes the progress of each node in the run to its Machine's status.update. The
// phase is Updating while the run is changing the node.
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

// updating reports whether the cluster's last run, run, is currently changing the node with the
// progress u. After a run has stopped or failed, a node may be left halfway, but it is not updating
// any more.
func updating(u *v1.MachineUpdate, run *v1.ClusterRun) bool {
	return u != nil && run != nil && u.Run == run.ID && run.State == string(engine.Running) && runs.Active(u.State)
}

// adminCerts issues admin certificates from the cluster CA. A run may last longer than a
// certificate is valid, so a new one is issued after half the validity.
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
