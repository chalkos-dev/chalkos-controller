package controllers_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	clientretry "k8s.io/client-go/util/retry"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrlconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// testEnv is the envtest environment. Tests use it to create clients for other users.
var testEnv *envtest.Environment

// k8sClient talks to the envtest API server directly, without the manager's cache.
var k8sClient client.Client

// retry is the reconcilers' retry interval in the tests.
const retry = 500 * time.Millisecond

var (
	// envOnce starts the envtest API server and the managers for the first test that needs them.
	envOnce sync.Once
	envErr  error
	// stopEnv stops the managers and the API server once the tests have run.
	stopEnv func()
)

// TestMain stops the envtest API server and the managers if a test started them.
func TestMain(m *testing.M) {
	code := m.Run()
	if stopEnv != nil {
		stopEnv()
	}
	os.Exit(code)
}

// useEnv starts an envtest API server with the CRDs and a manager with the reconcilers on its first
// call, and fails t if that does not work. Tests that use testEnv or k8sClient must call it,
// usually through namespace. The other tests run without an API server.
func useEnv(t testing.TB) {
	t.Helper()
	envOnce.Do(func() { envErr = startEnv() })
	if envErr != nil {
		t.Fatal(envErr)
	}
}

func startEnv() error {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		return errors.New("KUBEBUILDER_ASSETS is not set: run the tests in nix develop")
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd"), filepath.Join("..", "..", "test", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	// As in test/crd: the sandbox of a Nix build has no default route to advertise.
	args := env.ControlPlane.GetAPIServer().Configure()
	args.Set("advertise-address", "127.0.0.1")
	args.Set("endpoint-reconciler-type", "none")
	cfg, err := env.Start()
	if err != nil {
		return fmt.Errorf("start envtest: %w", err)
	}
	testEnv = env
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 2)
	if err = start(ctx, cfg, done); err != nil {
		cancel()
		_ = env.Stop()
		return err
	}
	stopEnv = func() {
		cancel()
		for range 2 {
			if err := <-done; err != nil {
				os.Stderr.WriteString("manager: " + err.Error() + "\n")
			}
		}
		if err := env.Stop(); err != nil {
			os.Stderr.WriteString("stop envtest: " + err.Error() + "\n")
		}
	}
	return nil
}

// observeHourly is a namespace whose nodes are only read again every hour, and not every second
// like in the others. If a Machine there shows a change quickly, the controller did not depend on
// the next observe to find it.
const observeHourly = "observe-hourly"

// start sets up k8sClient and starts two managers with the reconcilers, one for the namespace
// observeHourly and one for all others. Both send their result to done once ctx ends.
func start(ctx context.Context, cfg *rest.Config, done chan<- error) error {
	scheme := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(scheme), v1.AddToScheme(scheme), api.AddToScheme(scheme)); err != nil {
		return err
	}
	var err error
	if k8sClient, err = client.New(cfg, client.Options{Scheme: scheme}); err != nil {
		return err
	}
	if err := k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: observeHourly}}); err != nil {
		return err
	}
	newManager := func(c cache.Options) (ctrl.Manager, error) {
		// The two managers run controllers with the same names.
		return ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}, Cache: c,
			Client:     controllers.ClientOptions(),
			Controller: ctrlconfig.Controller{SkipNameValidation: ptr.To(true)}})
	}
	// ProvisionClasses are cluster-scoped, so the namespace selector cannot apply to them.
	mgr, err := newManager(cache.Options{DefaultFieldSelector: fields.OneTermNotEqualSelector("metadata.namespace", observeHourly),
		ByObject: map[client.Object]cache.ByObject{&api.ProvisionClass{}: {Field: fields.Everything()}}})
	if err != nil {
		return err
	}
	if err := fleetReconcilers(mgr, time.Second); err != nil {
		return err
	}
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return err
	}
	kc, err := compiler.NewCompiler(cfg, hc)
	if err != nil {
		return err
	}
	engine := provision.NewEngine(kc)
	if err := (&controllers.ProvisionClassReconciler{Client: mgr.GetClient(), Engine: engine, Retry: retry}).SetupWithManager(mgr); err != nil {
		return err
	}
	dc, err := discovery.NewDiscoveryClientForConfigAndClient(cfg, hc)
	if err != nil {
		return err
	}
	// With this long resync, a finished Provision is only evaluated again after a change. The tests
	// can therefore show that a change is noticed without a resync.
	if err := (&controllers.ProvisionReconciler{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Discovery: dc, Recorder: mgr.GetEventRecorder("chalkos-controller"),
		Engine: engine, Poll: 200 * time.Millisecond, Resync: time.Hour}).SetupWithManager(mgr); err != nil {
		return err
	}
	hourly, err := newManager(cache.Options{DefaultNamespaces: map[string]cache.Config{observeHourly: {}}})
	if err != nil {
		return err
	}
	if err := fleetReconcilers(hourly, time.Hour); err != nil {
		return err
	}
	if err := applyPolicies(ctx); err != nil {
		return err
	}
	go func() { done <- mgr.Start(ctx) }()
	go func() { done <- hourly.Start(ctx) }()
	return nil
}

// fleetReconcilers adds the reconcilers of pools, Clusters, Machines and Operations to mgr, with
// the runners of their jobs. Installed nodes are read again every observe.
func fleetReconcilers(mgr ctrl.Manager, observe time.Duration) error {
	if err := (&controllers.MachinePoolReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		return err
	}
	rec := mgr.GetEventRecorder("chalkos-controller")
	runner := &controllers.Runner{Client: mgr.GetClient(), Reader: mgr.GetAPIReader(), Recorder: rec,
		Executor: runs.ExecutorPrefix + "test", LeaseDuration: 10 * time.Second, Poll: 100 * time.Millisecond}
	jobs := &runs.Manager[runs.Job]{Execute: runner.Execute}
	if err := mgr.Add(jobs); err != nil {
		return err
	}
	opRunner := &controllers.OpRunner{Client: endsWatched{mgr.GetClient()}, Reader: mgr.GetAPIReader(), Recorder: rec,
		Executor: runs.ExecutorPrefix + "test", LeaseDuration: 10 * time.Second, Poll: 100 * time.Millisecond, Timeout: 20 * time.Second}
	opJobs := &runs.Manager[ops.Job]{Execute: opRunner.Execute}
	if err := mgr.Add(opJobs); err != nil {
		return err
	}
	operations := &controllers.OperationReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Ops: opJobs,
		RetryAfter: time.Second, LeaseRetry: time.Second, Retry: retry, History: 30 * time.Minute}
	opJobs.Ended = operations.JobEnded
	if err := operations.SetupWithManager(mgr); err != nil {
		return err
	}
	observations := &controllers.Observations{}
	cr := &controllers.ClusterReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Concurrency: 4,
		Runs: jobs, Observations: observations, Retry: retry, RetryAfter: time.Second, LeaseRetry: time.Second, Resync: time.Second}
	jobs.Ended = cr.JobEnded
	if err := cr.SetupWithManager(mgr); err != nil {
		return err
	}
	timing := controllers.Timing{Observe: observe, Retry: retry, Call: 2 * time.Second, Install: 30 * time.Second, Concurrency: 4}
	return (&controllers.MachineReconciler{Client: mgr.GetClient(), SecretReader: mgr.GetAPIReader(), Recorder: rec, Timing: timing,
		Observations: observations, RetryAfter: time.Second}).SetupWithManager(mgr)
}

// applyPolicies creates every object in config/policy.
func applyPolicies(ctx context.Context) error {
	files, err := filepath.Glob(filepath.Join("..", "..", "config", "policy", "*.yaml"))
	if err != nil {
		return err
	}
	for _, name := range files {
		if filepath.Base(name) == "kustomization.yaml" {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
		for {
			var u unstructured.Unstructured
			if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if err := k8sClient.Create(ctx, &u); err != nil {
				return fmt.Errorf("%s: create %s: %w", name, u.GetName(), err)
			}
		}
	}
	return nil
}

// userClient returns a client for the user name, who has no permissions until a test grants some.
func userClient(t *testing.T, name string) client.Client {
	t.Helper()
	useEnv(t)
	u, err := testEnv.AddUser(envtest.User{Name: name}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(u.Config(), client.Options{Scheme: k8sClient.Scheme()})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// grant lets the user create, get, list and change the resources of fleet.chalkos.dev in ns.
func grant(t *testing.T, ns, user string, resources ...string) {
	t.Helper()
	role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: user}, Rules: []rbacv1.PolicyRule{{
		APIGroups: []string{v1.GroupVersion.Group}, Resources: resources, Verbs: []string{"create", "get", "list", "patch", "update"},
	}}}
	binding := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: user},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: user},
		Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: user}}}
	create(t, ns, role, binding)
}

// eventually polls check until it returns nil. If that takes too long, the test fails with the last
// error.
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

// namespace creates a new namespace for the test. envtest runs no namespace controller, so the
// Clusters in it are deleted when the test ends, to stop the reconcilers from working on them.
func namespace(t *testing.T) string {
	t.Helper()
	useEnv(t)
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "fleet-"}}
	if err := k8sClient.Create(t.Context(), ns); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := k8sClient.DeleteAllOf(context.Background(), &v1.Cluster{}, client.InNamespace(ns.Name)); err != nil {
			t.Errorf("delete the Clusters of %s: %v", ns.Name, err)
		}
	})
	return ns.Name
}

// create creates the objects in namespace ns.
func create(t *testing.T, ns string, objs ...client.Object) {
	t.Helper()
	useEnv(t)
	for _, o := range objs {
		o.SetNamespace(ns)
		if err := k8sClient.Create(t.Context(), o); err != nil {
			t.Fatalf("create %s: %v", o.GetName(), err)
		}
	}
}

// update changes the object name in ns and retries after a conflict.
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

// setStatus changes the status of the Operation name in ns and retries after a conflict.
func setStatus(t *testing.T, ns, name string, change func(*v1.Operation)) error {
	t.Helper()
	return clientretry.RetryOnConflict(clientretry.DefaultRetry, func() error {
		var o v1.Operation
		if err := get(t, ns, name, &o); err != nil {
			return err
		}
		change(&o)
		return k8sClient.Status().Update(t.Context(), &o)
	})
}

// get reads the object name in ns.
func get(t *testing.T, ns, name string, obj client.Object) error {
	return k8sClient.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: name}, obj)
}

// ready checks the Ready condition in conditions.
func ready(conditions []metav1.Condition, status metav1.ConditionStatus, reason, msg string) error {
	c := meta.FindStatusCondition(conditions, v1.ConditionReady)
	if c == nil || c.Status != status || c.Reason != reason || (msg != "" && c.Message != msg) {
		return fmt.Errorf("Ready = %+v, want %s %s %q", c, status, reason, msg)
	}
	return nil
}

func ref(name string) []v1.ConfigRef { return []v1.ConfigRef{{Name: name}} }

func pool(name string, machines map[string]v1.MachineSettings) *v1.MachinePool {
	return &v1.MachinePool{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       v1.MachinePoolSpec{ClusterRef: v1.LocalRef{Name: "c"}, ImageName: "img", Configs: ref("c"), Machines: machines},
	}
}

// secretDoc returns a config document with one Secret called name.
func secretDoc(name string) string {
	return "apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: " + name + "}\nspec: {data: {k: " + name + "}}\n"
}

func machineConfig(name, documents string) *v1.MachineConfig {
	return &v1.MachineConfig{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1.MachineConfigSpec{Documents: nodetest.Documents(documents)}}
}

// clusterObj returns a Cluster whose nodes get the MachineConfig a. Its image img is in a registry
// that does not exist.
func clusterObj(name string) *v1.Cluster {
	return &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1.ClusterSpec{
		Images:  map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: "registry.example/img:v1"}}},
		Configs: ref("a"),
	}}
}

// machineOf returns a hand-written Machine of the cluster c and the given pool.
func machineOf(name, pool string, settings v1.MachineSettings) *v1.Machine {
	return &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: v1.MachineSpec{
		ClusterRef: v1.LocalRef{Name: "c"}, PoolRef: v1.LocalRef{Name: pool}, MachineSettings: settings,
	}}
}

// version returns the version that chalkctl computes for a config with these documents.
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

// TestPoolCreatesAndDeletesMachines: a pool creates a Machine for each entry in its list, owns it,
// and deletes it when the entry is removed.
func TestPoolCreatesAndDeletesMachines(t *testing.T) {
	ns := namespace(t)
	p := pool("p", map[string]v1.MachineSettings{
		"n1": {Address: "10.0.0.1", Configs: ref("d"), Facts: &apiextensionsv1.JSON{Raw: []byte(`{"slots": 12345678901234567}`)}},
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
			if !metav1.IsControlledBy(&m, p) || m.Labels[v1.LabelCluster] != "c" || m.Spec.ClusterRef.Name != "c" || m.Spec.PoolRef.Name != "p" ||
				m.Spec.Address != want.Address || m.Spec.Locked != want.Locked || !slices.Equal(m.Spec.Configs, want.Configs) {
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
		if m.Spec.Address != "10.0.0.11" || m.Spec.Configs != nil || m.Spec.Facts != nil {
			return fmt.Errorf("Machine n1: %+v", m.Spec)
		}
		return nil
	})
}

// TestPoolRefusesAMachineItDoesNotOwn: a pool does not touch a Machine with a listed name that it
// does not own. Once that Machine is gone, the pool creates its own.
func TestPoolRefusesAMachineItDoesNotOwn(t *testing.T) {
	ns := namespace(t)
	hand := machineOf("n1", "other", v1.MachineSettings{Address: "10.0.0.9"})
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

// TestClusterStatus: the status lists members from a pool's inline machines and from separate
// Machines. Each Machine's desired config version follows its MachineConfigs.
func TestClusterStatus(t *testing.T) {
	ns := namespace(t)
	n2 := machineOf("n2", "p", v1.MachineSettings{Address: "10.0.0.2", Configs: ref("e")})
	c := clusterObj("c")
	c.Spec.Configs = append(c.Spec.Configs, ref("b")...)
	create(t, ns,
		c,
		machineConfig("a", secretDoc("a")), machineConfig("b", secretDoc("b")),
		machineConfig("c", secretDoc("c")), machineConfig("d", secretDoc("d")),
		machineConfig("e", sourceDoc("e", "kubernetes://site/k")),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "site"}, Data: map[string][]byte{"k": []byte("s3cret")}},
		pool("p", map[string]v1.MachineSettings{"n1": {Address: "10.0.0.1", Configs: ref("d")}}),
		n2,
	)
	want := version(t, secretDoc("a"), secretDoc("b"), secretDoc("c"), secretDoc("d"))
	// n2's Secret e takes its value from the Secret site. The version must be the same as if the
	// value were written in spec.data.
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
		if err := desired(t, ns, "n1", want, controllers.ReasonNotObserved, ""); err != nil {
			return err
		}
		return desired(t, ns, "n2", wantN2, controllers.ReasonNotObserved, "")
	})

	update(t, ns, "d", &v1.MachineConfig{}, func(mc *v1.MachineConfig) { mc.Spec.Documents = nodetest.Documents(secretDoc("d2")) })
	want = version(t, secretDoc("a"), secretDoc("b"), secretDoc("c"), secretDoc("d2"))
	eventually(t, func() error { return desired(t, ns, "n1", want, controllers.ReasonNotObserved, "") })
}

// sourceDoc returns a config document with one Secret called name, whose key k takes its value from
// uri.
func sourceDoc(name, uri string) string {
	return "apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: " + name + "}\nspec: {sources: {k: \"" + uri + "\"}}\n"
}

// TestSecretSourcesThatDoNotResolve: a Machine's desired version stays unknown if a Secret source
// in its config uses an unsupported provider, a missing Secret or a missing key. The UpToDate
// condition says which one it is.
func TestSecretSourcesThatDoNotResolve(t *testing.T) {
	ns := namespace(t)
	create(t, ns,
		clusterObj("c"),
		machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")),
		machineConfig("file", sourceDoc("s", "file://s.txt")),
		machineConfig("missing", sourceDoc("s", "kubernetes://missing/k")),
		machineConfig("nokey", sourceDoc("s", "kubernetes://site/other")),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "site"}, Data: map[string][]byte{"k": []byte("s3cret")}},
		pool("p", map[string]v1.MachineSettings{
			"n1": {Configs: ref("file")}, "n2": {Configs: ref("missing")}, "n3": {Configs: ref("nokey")},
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

// desired checks the desired version of a Machine and the reason of its UpToDate condition. The
// message is only checked if msg is not empty.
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

// TestClusterNotReady: a Cluster that cannot be built from its objects is not ready and shows the
// error. Another Cluster in the namespace stays ready.
func TestClusterNotReady(t *testing.T) {
	const notBuilt = "MachinePool/p: MachinePool p: imageName names nope, which the images of Cluster c do not define"
	ns := namespace(t)
	p := pool("p", nil)
	p.Spec.ImageName = "nope"
	other := pool("q", nil)
	other.Spec.ClusterRef.Name = "d"
	create(t, ns, clusterObj("c"), clusterObj("d"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), p, other)
	eventually(t, func() error {
		if err := clusterReady(t, ns, metav1.ConditionFalse, controllers.ReasonBuildFailed, notBuilt, "c"); err != nil {
			return err
		}
		return clusterReady(t, ns, metav1.ConditionTrue, controllers.ReasonBuilt, "", "d")
	})

	update(t, ns, "p", &v1.MachinePool{}, func(p *v1.MachinePool) { p.Spec.ImageName = "img" })
	eventually(t, func() error { return clusterReady(t, ns, metav1.ConditionTrue, controllers.ReasonBuilt, "", "c", "d") })
}

// TestAMissingMachineConfig: a Cluster is not ready while one of its MachineConfigs does not exist,
// and becomes ready once it is created.
func TestAMissingMachineConfig(t *testing.T) {
	const missing = "Cluster/c: Cluster c: configs[0] names the MachineConfig a, which does not exist"
	ns := namespace(t)
	create(t, ns, clusterObj("c"), machineConfig("c", secretDoc("c")), pool("p", nil))
	eventually(t, func() error {
		return clusterReady(t, ns, metav1.ConditionFalse, controllers.ReasonBuildFailed, missing, "c")
	})

	create(t, ns, machineConfig("a", secretDoc("a")))
	eventually(t, func() error { return clusterReady(t, ns, metav1.ConditionTrue, controllers.ReasonBuilt, "", "c") })
}

// clusterReady checks the Ready condition of the given Clusters in ns.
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

// TestAnOrphanedMachineIsADocument: a Machine that lost its owning pool counts as a separate
// declaration. It then clashes with the pool's entry of the same name, so the cluster does not
// build. The Machine keeps its desired version, and UpToDate becomes unknown.
func TestAnOrphanedMachineIsADocument(t *testing.T) {
	ns := namespace(t)
	create(t, ns, clusterObj("c"),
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

// TestMachinesAreLabelledWithTheirCluster: a hand-written Machine is labelled with the cluster from
// its clusterRef, and the label is restored after a change.
func TestMachinesAreLabelledWithTheirCluster(t *testing.T) {
	ns := namespace(t)
	create(t, ns, pool("p", nil), machineOf("n1", "p", v1.MachineSettings{}))
	labelled := func() error {
		var m v1.Machine
		if err := get(t, ns, "n1", &m); err != nil {
			return err
		}
		if got := m.Labels[v1.LabelCluster]; got != "c" {
			return fmt.Errorf("labels %v, want cluster c", m.Labels)
		}
		return nil
	}
	eventually(t, labelled)
	update(t, ns, "n1", &v1.Machine{}, func(m *v1.Machine) { m.Labels[v1.LabelCluster] = "d" })
	eventually(t, labelled)
}
