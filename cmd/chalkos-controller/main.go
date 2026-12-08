// Command chalkos-controller runs the controller that manages chalkos fleets: a controller-runtime
// manager with the fleet.chalkos.dev kinds in its scheme, health and readiness probes and optional
// leader election, and the reconcilers of package controllers.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	fleetv1alpha1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// Leader election takes a Lease and records events.
// +kubebuilder:rbac:groups=coordination.k8s.io,resources=leases,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// version is the release, which the Nix build sets with -X main.version.
var version = "dev"

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "chalkos-controller: %v\n", err)
		os.Exit(1)
	}
}

// newScheme is the scheme of the manager's client: the built-in kinds and fleet.chalkos.dev.
func newScheme() (*runtime.Scheme, error) {
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		return nil, err
	}
	if err := fleetv1alpha1.AddToScheme(s); err != nil {
		return nil, err
	}
	return s, nil
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("chalkos-controller", flag.ContinueOnError)
	fs.SetOutput(out)
	var (
		showVersion bool
		metricsAddr string
		probeAddr   string
		leaderElect bool
		retry       time.Duration
		timing      controllers.Timing
	)
	fs.BoolVar(&showVersion, "version", false, "Print the version and exit.")
	fs.StringVar(&metricsAddr, "metrics-bind-address", "0", "Address the metrics endpoint binds to, such as :8080; 0 turns it off.")
	fs.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address the health and readiness probes bind to.")
	fs.BoolVar(&leaderElect, "leader-elect", false, "Elect a leader, so that only one of several replicas acts.")
	fs.DurationVar(&retry, "retry-interval", 30*time.Second, "How soon the controller tries again what it could not do, such as reading an image or a secrets store.")
	fs.DurationVar(&timing.Observe, "observe-interval", 2*time.Minute, "How often the controller reads the status of an installed node.")
	fs.DurationVar(&timing.Call, "node-call-timeout", 10*time.Second, "How long a read of a node's status, or reaching a node to install it, may take.")
	fs.DurationVar(&timing.Install, "install-timeout", 30*time.Minute, "How long one install may take, the node's pull of its image included.")
	fs.IntVar(&timing.Concurrency, "machine-concurrency", 4, "How many Machines, and how many Clusters, the controller works on at once.")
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
	})
	if err != nil {
		return fmt.Errorf("create the manager: %w", err)
	}
	if err := (&controllers.MachinePoolReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the MachinePool reconciler: %w", err)
	}
	if err := (&controllers.ClusterReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Concurrency: timing.Concurrency}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the Cluster reconciler: %w", err)
	}
	rec := mgr.GetEventRecorder("chalkos-controller")
	if err := (&controllers.FleetReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Retry: retry}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the Fleet reconciler: %w", err)
	}
	timing.Retry = retry
	if err := (&controllers.MachineReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Timing: timing}).SetupWithManager(mgr); err != nil {
		return fmt.Errorf("set up the Machine reconciler: %w", err)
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
