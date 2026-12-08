package controllers_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/config"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// k8sClient reads and writes the envtest API server directly, past the manager's cache.
var k8sClient client.Client

// retry is how soon the reconcilers try again in the tests.
const retry = 500 * time.Millisecond

// TestMain runs the reconcilers in a manager against an envtest API server that serves the CRDs.
func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		os.Stderr.WriteString("KUBEBUILDER_ASSETS is not set: run the tests in nix develop\n")
		os.Exit(1)
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd")},
		ErrorIfCRDPathMissing: true,
	}
	// As in test/crd: a Nix build's sandbox has no default route to advertise.
	args := env.ControlPlane.GetAPIServer().Configure()
	args.Set("advertise-address", "127.0.0.1")
	args.Set("endpoint-reconciler-type", "none")
	cfg, err := env.Start()
	if err != nil {
		os.Stderr.WriteString("start envtest: " + err.Error() + "\n")
		os.Exit(1)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	if err = start(ctx, cfg, done); err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		_ = env.Stop()
		os.Exit(1)
	}
	code := m.Run()
	cancel()
	if err := <-done; err != nil {
		os.Stderr.WriteString("manager: " + err.Error() + "\n")
	}
	if err := env.Stop(); err != nil {
		os.Stderr.WriteString("stop envtest: " + err.Error() + "\n")
	}
	os.Exit(code)
}

// start sets up k8sClient and starts a manager with the reconcilers, which sends its result to
// done once ctx ends.
func start(ctx context.Context, cfg *rest.Config, done chan<- error) error {
	scheme := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(scheme), v1.AddToScheme(scheme)); err != nil {
		return err
	}
	var err error
	if k8sClient, err = client.New(cfg, client.Options{Scheme: scheme}); err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
	if err != nil {
		return err
	}
	if err := (&controllers.MachinePoolReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		return err
	}
	rec := mgr.GetEventRecorder("chalkos-controller")
	runner := &controllers.Runner{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Recorder: rec,
		Executor: runs.ExecutorPrefix + "test", LeaseDuration: 10 * time.Second, Poll: 100 * time.Millisecond}
	jobs := &runs.Manager{Execute: runner.Execute}
	if err := mgr.Add(jobs); err != nil {
		return err
	}
	observations := &controllers.Observations{}
	cr := &controllers.ClusterReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Concurrency: 4,
		Runs: jobs, Observations: observations, RetryAfter: time.Second, LeaseRetry: time.Second, Resync: time.Second}
	jobs.Ended = cr.JobEnded
	if err := cr.SetupWithManager(mgr); err != nil {
		return err
	}
	if err := (&controllers.FleetReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Retry: retry, Resync: time.Second}).SetupWithManager(mgr); err != nil {
		return err
	}
	timing := controllers.Timing{Observe: time.Second, Retry: retry, Call: 2 * time.Second, Install: 30 * time.Second, Concurrency: 4}
	if err := (&controllers.MachineReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Timing: timing,
		Observations: observations}).SetupWithManager(mgr); err != nil {
		return err
	}
	go func() { done <- mgr.Start(ctx) }()
	return nil
}

// eventually polls check until it returns nil, and fails the test with its last error when that
// takes too long.
func eventually(t *testing.T, check func() error) {
	t.Helper()
	var last error
	err := wait.PollUntilContextTimeout(t.Context(), 20*time.Millisecond, 30*time.Second, true, func(context.Context) (bool, error) {
		last = check()
		return last == nil, nil
	})
	if err != nil {
		t.Fatalf("%v: %v", err, last)
	}
}

// namespace creates a namespace of its own for the test, as each holds one fleet.
func namespace(t *testing.T) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "fleet-"}}
	if err := k8sClient.Create(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	return ns.Name
}

// create creates the objects in namespace ns.
func create(t *testing.T, ns string, objs ...client.Object) {
	t.Helper()
	for _, o := range objs {
		o.SetNamespace(ns)
		if err := k8sClient.Create(t.Context(), o); err != nil {
			t.Fatalf("create %s: %v", o.GetName(), err)
		}
	}
}

// update gets the object of ns, changes it and updates it, again after a conflict.
func update[T client.Object](t *testing.T, ns, name string, obj T, change func(T)) {
	t.Helper()
	eventually(t, func() error {
		if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: name}, obj); err != nil {
			return err
		}
		change(obj)
		return k8sClient.Update(t.Context(), obj)
	})
}

// get reads the object of ns.
func get(t *testing.T, ns, name string, obj client.Object) error {
	return k8sClient.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: name}, obj)
}

// ready checks the Ready condition of conditions.
func ready(conditions []metav1.Condition, status metav1.ConditionStatus, reason, msg string) error {
	c := meta.FindStatusCondition(conditions, v1.ConditionReady)
	if c == nil || c.Status != status || c.Reason != reason || (msg != "" && c.Message != msg) {
		return fmt.Errorf("Ready = %+v, want %s %s %q", c, status, reason, msg)
	}
	return nil
}

func ref(name string) []v1.File { return []v1.File{{MachineConfigRef: v1.LocalRef{Name: name}}} }

func pool(name string, machines map[string]v1.MachineSettings) *v1.MachinePool {
	return &v1.MachinePool{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1.MachinePoolSpec{ClusterRef: v1.LocalRef{Name: "c"}, ImageName: "img", Files: ref("c"), Machines: machines},
	}
}

// secretDoc is a config document of one Secret of the name.
func secretDoc(name string) string {
	return "apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: " + name + "}\nspec: {data: {k: " + name + "}}\n"
}

func machineConfig(name, documents string) *v1.MachineConfig {
	return &v1.MachineConfig{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1.MachineConfigSpec{Documents: documents}}
}

func fleetObj(name string) *v1.Fleet {
	return &v1.Fleet{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1.FleetSpec{
		Images: map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: "registry.example/img:v1"}}},
		Files:  ref("a"),
	}}
}

// version is the version chalkctl computes of a config of these documents.
func version(t *testing.T, documents ...string) string {
	t.Helper()
	docs, err := config.Parse(strings.NewReader(strings.Join(documents, "---\n")))
	if err != nil {
		t.Fatal(err)
	}
	e, err := config.Encode(docs)
	if err != nil {
		t.Fatal(err)
	}
	return e.Version
}

// TestPoolCreatesAndDeletesMachines keeps a Machine for each of a pool's machines, owned by the
// pool, and deletes the one the pool no longer lists.
func TestPoolCreatesAndDeletesMachines(t *testing.T) {
	ns := namespace(t)
	p := pool("p", map[string]v1.MachineSettings{
		"n1": {Address: "10.0.0.1", Files: ref("d"), Facts: &apiextensionsv1.JSON{Raw: []byte(`{"slots": 12345678901234567}`)}},
		"n2": {Address: "10.0.0.2", Locked: true},
	})
	create(t, ns, p)
	eventually(t, func() error {
		var l v1.MachineList
		if err := k8sClient.List(t.Context(), &l, client.InNamespace(ns)); err != nil {
			return err
		}
		if len(l.Items) != 2 {
			return fmt.Errorf("%d Machines", len(l.Items))
		}
		for _, m := range l.Items {
			want := p.Spec.Machines[m.Name]
			if !metav1.IsControlledBy(&m, p) || m.Labels[v1.LabelCluster] != "c" || m.Spec.PoolRef.Name != "p" ||
				m.Spec.Address != want.Address || m.Spec.Locked != want.Locked || !slices.Equal(m.Spec.Files, want.Files) {
				return fmt.Errorf("Machine %s: %+v %+v", m.Name, m.ObjectMeta, m.Spec)
			}
		}
		if got := string(l.Items[0].Spec.Facts.Raw); got != `{"slots":12345678901234567}` {
			return fmt.Errorf("facts of n1 = %s", got)
		}
		if err := get(t, ns, "p", p); err != nil {
			return err
		}
		if p.Status.ObservedGeneration != p.Generation {
			return fmt.Errorf("observedGeneration %d of generation %d", p.Status.ObservedGeneration, p.Generation)
		}
		return ready(p.Status.Conditions, metav1.ConditionTrue, controllers.ReasonMachinesApplied, "")
	})

	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) {
		delete(p.Spec.Machines, "n2")
		p.Spec.Machines["n1"] = v1.MachineSettings{Address: "10.0.0.11"}
	})
	eventually(t, func() error {
		var m v1.Machine
		if err := get(t, ns, "n2", &m); !apierrors.IsNotFound(err) {
			return fmt.Errorf("Machine n2: %v", err)
		}
		if err := get(t, ns, "n1", &m); err != nil {
			return err
		}
		if m.Spec.Address != "10.0.0.11" || m.Spec.Files != nil || m.Spec.Facts != nil {
			return fmt.Errorf("Machine n1: %+v", m.Spec)
		}
		return nil
	})
}

// TestPoolRefusesAMachineItDoesNotOwn leaves a Machine of a name the pool lists alone while the pool
// does not own it, and takes the name once the Machine is gone.
func TestPoolRefusesAMachineItDoesNotOwn(t *testing.T) {
	ns := namespace(t)
	hand := &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Spec: v1.MachineSpec{
		PoolRef: v1.LocalRef{Name: "other"}, MachineSettings: v1.MachineSettings{Address: "10.0.0.9"},
	}}
	create(t, ns, hand)
	p := pool("p", map[string]v1.MachineSettings{"n1": {Address: "10.0.0.1"}})
	create(t, ns, p)
	eventually(t, func() error {
		if err := get(t, ns, "p", p); err != nil {
			return err
		}
		return ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonMachineConflict,
			"the Machines n1 exist, and the pool does not own them; delete them or remove them from machines")
	})
	var m v1.Machine
	if err := get(t, ns, "n1", &m); err != nil {
		t.Fatal(err)
	}
	if m.Spec.Address != "10.0.0.9" || len(m.OwnerReferences) > 0 {
		t.Fatalf("the pool changed the Machine it does not own: %+v %+v", m.OwnerReferences, m.Spec)
	}

	if err := k8sClient.Delete(t.Context(), hand); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() error {
		if err := get(t, ns, "n1", &m); err != nil {
			return err
		}
		if !metav1.IsControlledBy(&m, p) || m.Spec.Address != "10.0.0.1" {
			return fmt.Errorf("Machine n1: %+v %+v", m.OwnerReferences, m.Spec)
		}
		if err := get(t, ns, "p", p); err != nil {
			return err
		}
		return ready(p.Status.Conditions, metav1.ConditionTrue, controllers.ReasonMachinesApplied, "")
	})
}

// TestClusterStatus lists the cluster's members, from a pool's machines and from a Machine of its
// own, and writes each Machine's desired config version, which follows its MachineConfigs.
func TestClusterStatus(t *testing.T) {
	ns := namespace(t)
	n2 := &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "n2"}, Spec: v1.MachineSpec{
		PoolRef: v1.LocalRef{Name: "p"}, MachineSettings: v1.MachineSettings{Address: "10.0.0.2", Files: ref("e")},
	}}
	create(t, ns,
		fleetObj("f"),
		&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}, Spec: v1.ClusterSpec{Files: ref("b")}},
		machineConfig("a", secretDoc("a")), machineConfig("b", secretDoc("b")),
		machineConfig("c", secretDoc("c")), machineConfig("d", secretDoc("d")),
		machineConfig("e", sourceDoc("e", "kubernetes://site/k")),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "site"}, Data: map[string][]byte{"k": []byte("s3cret")}},
		pool("p", map[string]v1.MachineSettings{"n1": {Address: "10.0.0.1", Files: ref("d")}}),
		n2,
	)
	want := version(t, secretDoc("a"), secretDoc("b"), secretDoc("c"), secretDoc("d"))
	// n2's Secret e takes its value from the Secret site, as if it were written in spec.data.
	wantN2 := version(t, secretDoc("a"), secretDoc("b"), secretDoc("c"),
		"apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: e}\nspec: {data: {k: s3cret}}\n")
	eventually(t, func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		members := []v1.ClusterMember{{Name: "n1", Pool: "p", Address: "10.0.0.1"}, {Name: "n2", Pool: "p", Address: "10.0.0.2"}}
		if !slices.Equal(c.Status.Members, members) || c.Status.ObservedGeneration != c.Generation {
			return fmt.Errorf("Cluster status: %+v", c.Status)
		}
		if err := ready(c.Status.Conditions, metav1.ConditionTrue, controllers.ReasonBuilt, ""); err != nil {
			return err
		}
		var f v1.Fleet
		if err := get(t, ns, "f", &f); err != nil {
			return err
		}
		if err := ready(f.Status.Conditions, metav1.ConditionTrue, controllers.ReasonBuilt, ""); err != nil {
			return fmt.Errorf("Fleet: %w", err)
		}
		if err := desired(t, ns, "n1", want, controllers.ReasonNotObserved, ""); err != nil {
			return err
		}
		return desired(t, ns, "n2", wantN2, controllers.ReasonNotObserved, "")
	})

	update(t, ns, "d", &v1.MachineConfig{}, func(mc *v1.MachineConfig) { mc.Spec.Documents = secretDoc("d2") })
	want = version(t, secretDoc("a"), secretDoc("b"), secretDoc("c"), secretDoc("d2"))
	eventually(t, func() error { return desired(t, ns, "n1", want, controllers.ReasonNotObserved, "") })
}

// sourceDoc is a config document of one Secret of the name whose key k takes its value from uri.
func sourceDoc(name, uri string) string {
	return "apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: " + name + "}\nspec: {sources: {k: \"" + uri + "\"}}\n"
}

// TestSecretSourcesThatDoNotResolve leaves the desired version of a Machine unknown when a
// Secret source of its config names a provider the controller does not read, a missing Secret or
// a missing key, and says which in its UpToDate condition.
func TestSecretSourcesThatDoNotResolve(t *testing.T) {
	ns := namespace(t)
	create(t, ns,
		fleetObj("f"),
		&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}},
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		machineConfig("file", sourceDoc("s", "file://s.txt")),
		machineConfig("missing", sourceDoc("s", "kubernetes://missing/k")),
		machineConfig("nokey", sourceDoc("s", "kubernetes://site/other")),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "site"}, Data: map[string][]byte{"k": []byte("s3cret")}},
		pool("p", map[string]v1.MachineSettings{
			"n1": {Files: ref("file")}, "n2": {Files: ref("missing")}, "n3": {Files: ref("nokey")},
		}),
	)
	eventually(t, func() error {
		for name, msg := range map[string]string{
			"n1": `MachineConfig/file: Secret "s": resolve key "k": unknown secrets provider "file"`,
			"n2": `MachineConfig/missing: Secret "s": resolve key "k": read Secret ` + ns + `/missing: secrets "missing" not found`,
			"n3": `MachineConfig/nokey: Secret "s": resolve key "k": Secret ` + ns + `/site has no key "other"`,
		} {
			if err := desired(t, ns, name, "", controllers.ReasonSecretSources, msg); err != nil {
				return err
			}
		}
		return clusterReady(t, ns, metav1.ConditionTrue, controllers.ReasonBuilt, "", "c")
	})
}

// desired checks the desired version of a Machine and the reason of its UpToDate condition, and
// its message unless msg is empty.
func desired(t *testing.T, ns, name, version, reason, msg string) error {
	var m v1.Machine
	if err := get(t, ns, name, &m); err != nil {
		return err
	}
	if m.Status.Config == nil || m.Status.Config.Desired != version || m.Status.ObservedGeneration != m.Generation {
		return fmt.Errorf("Machine %s: config %+v, observedGeneration %d", name, m.Status.Config, m.Status.ObservedGeneration)
	}
	c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionUpToDate)
	if c == nil || c.Status != metav1.ConditionUnknown || c.Reason != reason || (msg != "" && c.Message != msg) {
		return fmt.Errorf("Machine %s: UpToDate = %+v, want Unknown %s %q", name, c, reason, msg)
	}
	return nil
}

// TestClusterNotReady makes the Cluster and the Fleet not ready with the error of a fleet that
// does not build, and a second Fleet makes both Fleets not ready.
func TestClusterNotReady(t *testing.T) {
	ns := namespace(t)
	p := pool("p", nil)
	p.Spec.ImageName = "nope"
	create(t, ns, fleetObj("f"), &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}}, machineConfig("c", secretDoc("c")), p)
	notReady := func(msg string, fleets ...string) error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		if err := ready(c.Status.Conditions, metav1.ConditionFalse, controllers.ReasonBuildFailed, msg); err != nil {
			return fmt.Errorf("Cluster: %w", err)
		}
		for _, name := range fleets {
			var f v1.Fleet
			if err := get(t, ns, name, &f); err != nil {
				return err
			}
			if err := ready(f.Status.Conditions, metav1.ConditionFalse, controllers.ReasonBuildFailed, msg); err != nil {
				return fmt.Errorf("Fleet %s: %w", name, err)
			}
		}
		return nil
	}
	eventually(t, func() error {
		return notReady("MachinePool/p: MachinePool p: imageName names nope, which the Fleet's images do not define", "f")
	})

	create(t, ns, fleetObj("e"))
	eventually(t, func() error {
		return notReady("the namespace holds 2 Fleets, e, f; a namespace holds exactly one", "e", "f")
	})
}

// clusterReady checks the Ready condition of each Cluster of ns.
func clusterReady(t *testing.T, ns string, status metav1.ConditionStatus, reason, msg string, clusters ...string) error {
	for _, name := range clusters {
		var c v1.Cluster
		if err := get(t, ns, name, &c); err != nil {
			return err
		}
		if err := ready(c.Status.Conditions, status, reason, msg); err != nil {
			return fmt.Errorf("Cluster %s: %w", name, err)
		}
	}
	return nil
}

// fleetReady checks the Ready condition of each Fleet of ns.
func fleetReady(t *testing.T, ns string, status metav1.ConditionStatus, reason, msg string, fleets ...string) error {
	for _, name := range fleets {
		var f v1.Fleet
		if err := get(t, ns, name, &f); err != nil {
			return err
		}
		if err := ready(f.Status.Conditions, status, reason, msg); err != nil {
			return fmt.Errorf("Fleet %s: %w", name, err)
		}
	}
	return nil
}

// TestAClusterChangeReconcilesTheNamespace makes every Cluster and the Fleet not ready when one
// Cluster breaks the fleet, ready again once it is fixed, and not ready when a Cluster that a pool
// names is deleted.
func TestAClusterChangeReconcilesTheNamespace(t *testing.T) {
	ns := namespace(t)
	create(t, ns, fleetObj("f"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}},
		&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "d"}},
		pool("p", map[string]v1.MachineSettings{"n1": {}}),
	)
	built := func() error {
		if err := clusterReady(t, ns, metav1.ConditionTrue, controllers.ReasonBuilt, "", "c", "d"); err != nil {
			return err
		}
		return fleetReady(t, ns, metav1.ConditionTrue, controllers.ReasonBuilt, "", "f")
	}
	eventually(t, built)

	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.DependsOn = []v1.LocalRef{{Name: "d"}} })
	update(t, ns, "d", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.DependsOn = []v1.LocalRef{{Name: "c"}} })
	const cycle = "Cluster/c: Cluster c: dependsOn forms a cycle: c → d → c"
	eventually(t, func() error {
		if err := clusterReady(t, ns, metav1.ConditionFalse, controllers.ReasonBuildFailed, cycle, "c", "d"); err != nil {
			return err
		}
		return fleetReady(t, ns, metav1.ConditionFalse, controllers.ReasonBuildFailed, cycle, "f")
	})

	update(t, ns, "d", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.DependsOn = nil })
	eventually(t, built)

	if err := k8sClient.Delete(t.Context(), &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	const gone = "MachinePool/p: MachinePool p: clusterRef names the cluster c, which the fleet does not declare"
	eventually(t, func() error {
		if err := clusterReady(t, ns, metav1.ConditionFalse, controllers.ReasonBuildFailed, gone, "d"); err != nil {
			return err
		}
		return fleetReady(t, ns, metav1.ConditionFalse, controllers.ReasonBuildFailed, gone, "f")
	})
}

// TestAnOrphanedMachineIsADocument reads a Machine its pool no longer owns as a document of its
// own, which the pool's entry of the same name makes a second declaration: the fleet does not
// build, and the Machine keeps its desired version with UpToDate unknown for that reason.
func TestAnOrphanedMachineIsADocument(t *testing.T) {
	ns := namespace(t)
	create(t, ns, fleetObj("f"), &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}},
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		pool("p", map[string]v1.MachineSettings{"n1": {Address: "10.0.0.1"}}),
	)
	want := version(t, secretDoc("a"), secretDoc("c"))
	eventually(t, func() error { return desired(t, ns, "n1", want, controllers.ReasonNotObserved, "") })

	update(t, ns, "n1", &v1.Machine{}, func(m *v1.Machine) { m.OwnerReferences = nil })
	const twice = "Machine/n1: Machine n1: n1 is declared twice: here and in MachinePool/p"
	eventually(t, func() error {
		if err := clusterReady(t, ns, metav1.ConditionFalse, controllers.ReasonBuildFailed, twice, "c"); err != nil {
			return err
		}
		var p v1.MachinePool
		if err := get(t, ns, "p", &p); err != nil {
			return err
		}
		if err := ready(p.Status.Conditions, metav1.ConditionFalse, controllers.ReasonMachineConflict, ""); err != nil {
			return fmt.Errorf("MachinePool: %w", err)
		}
		return desired(t, ns, "n1", want, controllers.ReasonBuildFailed, "")
	})
}

// TestTwoFleetsWithoutAClusterAreNotReady makes both Fleets of a namespace not ready, with no
// Cluster in it.
func TestTwoFleetsWithoutAClusterAreNotReady(t *testing.T) {
	ns := namespace(t)
	create(t, ns, fleetObj("f"))
	eventually(t, func() error { return fleetReady(t, ns, metav1.ConditionTrue, controllers.ReasonBuilt, "", "f") })
	create(t, ns, fleetObj("e"))
	eventually(t, func() error {
		return fleetReady(t, ns, metav1.ConditionFalse, controllers.ReasonBuildFailed,
			"the namespace holds 2 Fleets, e, f; a namespace holds exactly one", "e", "f")
	})
}

// TestMachinesAreLabelledWithTheirCluster labels a hand-written Machine with its pool's cluster,
// follows a change of the pool's clusterRef, and drops the label when the pool is gone.
func TestMachinesAreLabelledWithTheirCluster(t *testing.T) {
	ns := namespace(t)
	create(t, ns, pool("p", nil), &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Spec: v1.MachineSpec{PoolRef: v1.LocalRef{Name: "p"}}})
	label := func(want string) func() error {
		return func() error {
			var m v1.Machine
			if err := get(t, ns, "n1", &m); err != nil {
				return err
			}
			if got, ok := m.Labels[v1.LabelCluster]; got != want || ok != (want != "") {
				return fmt.Errorf("labels %v, want cluster %q", m.Labels, want)
			}
			return nil
		}
	}
	eventually(t, label("c"))
	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) { p.Spec.ClusterRef.Name = "d" })
	eventually(t, label("d"))
	if err := k8sClient.Delete(t.Context(), &v1.MachinePool{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: ns}}); err != nil {
		t.Fatal(err)
	}
	eventually(t, label(""))
}
