// The comments // --8<-- mark the section the docs include.

// Command chalkos-controller runs the controller that manages chalkos clusters. It sets up a
// controller-runtime manager with the reconcilers of package controllers, health and readiness
// probes and optional leader election.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
	fleetv1alpha1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// Leader election takes a Lease and records events.
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// version is the release. The Nix build sets it with -X main.version.
var version = "dev"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "chalkos-controller: %v\n", err)
		os.Exit(1)
	}
}

// --8<-- [start:scheme]

// newScheme returns the scheme of the manager's client: the built-in kinds and fleet.chalkos.dev,
// whose kinds come from both chalkos and the controller's own API package.
func newScheme() (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), fleetv1alpha1.AddToScheme(s), api.AddToScheme(s)); err != nil {
		return nil, err
	}
	return s, nil
}

// --8<-- [end:scheme]

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("chalkos-controller", flag.ContinueOnError)
	fs.SetOutput(out)
	var (
		showVersion bool
		metricsAddr string
		probeAddr   string
		leaderElect bool
		retry       time.Duration
		provResync  time.Duration
		timing      controllers.Timing
		runTiming   struct{ lease, retry, poll, opTimeout, history, overdue time.Duration }
	)
	fs.BoolVar(&showVersion, "version", false, "Print the version and exit.")
	fs.StringVar(&metricsAddr, "metrics-bind-address", "0", "Address the metrics endpoint binds to, such as :8080; 0 turns it off.")
	fs.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address the health and readiness probes bind to.")
	fs.BoolVar(&leaderElect, "leader-elect", true, "Elect a leader, so that only one of several replicas acts; turn it off only for local development.")
	fs.DurationVar(&retry, "retry-interval", 30*time.Second, "How soon the controller tries again what it could not do, such as reading an image or a secrets store.")
	fs.DurationVar(&timing.Observe, "observe-interval", 2*time.Minute, "How often the controller reads the status of an installed node.")
	fs.DurationVar(&timing.Call, "node-call-timeout", 10*time.Second, "How long a read of a node's status, or reaching a node to install it, may take.")
	fs.DurationVar(&timing.Install, "install-timeout", 30*time.Minute, "How long one install may take, the node's pull of its image included.")
	fs.IntVar(&timing.Concurrency, "machine-concurrency", 4, "How many Machines, and how many Clusters, the controller works on at once.")
	fs.DurationVar(&runTiming.lease, "run-lease-duration", time.Minute, "How long a cluster's Lease holds after each renewal while the controller runs the cluster's nodes.")
	fs.DurationVar(&runTiming.retry, "run-retry", 5*time.Minute, "How long the controller waits before it tries again a run that failed, or failed to start.")
	fs.DurationVar(&runTiming.poll, "run-poll", 3*time.Second, "How often a run looks at a node it waits for, such as one that reboots.")
	fs.DurationVar(&runTiming.opTimeout, "operation-timeout", 10*time.Minute, "How long an Operation waits for one node to apply a rotation's phase, as chalkctl rotate's --timeout.")
	fs.DurationVar(&runTiming.overdue, "disruption-overdue", time.Hour, "How long a disruption may stay approved before the controller warns; it never stops waiting, since it cannot undo an interruption.")
	fs.DurationVar(&runTiming.history, "operation-history", 7*24*time.Hour, "How long the controller keeps the Operations it created itself, such as a Machine's removal, once they finished.")
	fs.DurationVar(&provResync, "provision-resync", time.Minute, "How often the controller evaluates a Provision whose objects are all applied and whose members all run.")
	zapOpts := zap.Options{}
	zapOpts.BindFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if showVersion {
		fmt.Fprintf(out, "chalkos-controller %s\n", version)
		return nil
	}

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zapOpts)))
	scheme, err := newScheme()
	if err != nil {
		return err
	}
	cfg, err := ctrl.GetConfig()
	if err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       "chalkos-controller.fleet.chalkos.dev",
		Client:                 controllers.ClientOptions(),
	})
	if err != nil {
		return fmt.Errorf("create the manager: %w", err)
	}
	if err := (&controllers.MachinePoolReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the MachinePool reconciler: %w", err)
	}
	// A pod's hostname is its name, so runs and Leases show controller/<pod> as their executor.
	host, err := os.Hostname()
	if err != nil {
		return fmt.Errorf("the controller's name for its runs: %w", err)
	}
	rec := mgr.GetEventRecorder("chalkos-controller")
	runner := &controllers.Runner{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Recorder: rec,
		Executor: runs.ExecutorPrefix + host, LeaseDuration: runTiming.lease, Poll: runTiming.poll}
	jobs := &runs.Manager[runs.Job]{Execute: runner.Execute}
	if err := mgr.Add(jobs); err != nil {
		return fmt.Errorf("add the run manager: %w", err)
	}
	opRunner := &controllers.OpRunner{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Recorder: rec,
		Executor: runs.ExecutorPrefix + host, LeaseDuration: runTiming.lease, Poll: runTiming.poll, Timeout: runTiming.opTimeout,
		Overdue: runTiming.overdue}
	opJobs := &runs.Manager[ops.Job]{Execute: opRunner.Execute}
	if err := mgr.Add(opJobs); err != nil {
		return fmt.Errorf("add the operation manager: %w", err)
	}
	operations := &controllers.OperationReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Ops: opJobs,
		RetryAfter: runTiming.retry, LeaseRetry: runTiming.lease / 2, Retry: retry, History: runTiming.history}
	opJobs.Ended = operations.JobEnded
	if err := operations.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the Operation reconciler: %w", err)
	}
	observations := &controllers.Observations{}
	clusters := &controllers.ClusterReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Concurrency: timing.Concurrency,
		Runs: jobs, Observations: observations, Retry: retry, RetryAfter: runTiming.retry, LeaseRetry: runTiming.lease / 2, Resync: timing.Observe}
	jobs.Ended = clusters.JobEnded
	if err := clusters.SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the Cluster reconciler: %w", err)
	}
	timing.Retry = retry
	if err := (&controllers.MachineReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Timing: timing,
		Observations: observations, RetryAfter: runTiming.retry}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the Machine reconciler: %w", err)
	}
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return err
	}
	kc, err := compiler.NewCompiler(cfg, hc)
	if err != nil {
		return fmt.Errorf("KRO's compiler: %w", err)
	}
	engine := provision.NewEngine(kc)
	if err := (&controllers.ProvisionClassReconciler{Client: mgr.GetClient(), Engine: engine, Retry: retry}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the ProvisionClass reconciler: %w", err)
	}
	dc, err := discovery.NewDiscoveryClientForConfigAndClient(cfg, hc)
	if err != nil {
		return err
	}
	if err := (&controllers.ProvisionReconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Discovery: dc, Recorder: rec,
		Engine: engine, Poll: 10 * time.Second, Resync: provResync}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the Provision reconciler: %w", err)
	}
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	ctrl.Log.Info("starting", "version", version)
	return mgr.Start(ctrl.SetupSignalHandler())
}
