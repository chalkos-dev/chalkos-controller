// The comments // --8<-- mark the section the docs include.

// Package crd_test checks the CRDs of config/crd against an envtest API server: the
// fleet.chalkos.dev objects of the chalkos API types round-trip, and the schemas refuse what
// they should.
package crd_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

const ns = "default"

// k8sClient talks to the envtest API server, which serves the CRDs of config/crd.
var k8sClient client.Client

func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		// The development shell and the go-test check set it to a directory with kube-apiserver
		// and etcd.
		os.Stderr.WriteString("KUBEBUILDER_ASSETS is not set: run the tests in nix develop\n")
		os.Exit(1)
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd")},
		ErrorIfCRDPathMissing: true,
	}
	// kube-apiserver advertises the address of the default route, and a Nix build's sandbox has
	// none. It refuses a loopback address while it keeps the kubernetes Service's endpoints, which
	// no test reads.
	args := env.ControlPlane.GetAPIServer().Configure()
	args.Set("advertise-address", "127.0.0.1")
	args.Set("endpoint-reconciler-type", "none")
	cfg, err := env.Start()
	if err != nil {
		os.Stderr.WriteString("start envtest: " + err.Error() + "\n")
		os.Exit(1)
	}
	scheme := runtime.NewScheme()
	if err := errors.Join(v1.AddToScheme(scheme), api.AddToScheme(scheme), autoscalingv1.AddToScheme(scheme)); err == nil {
		k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	}
	if err != nil {
		_ = env.Stop()
		os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(1)
	}
	code := m.Run()
	if err := env.Stop(); err != nil {
		os.Stderr.WriteString("stop envtest: " + err.Error() + "\n")
	}
	os.Exit(code)
}

func raw(s string) *apiextensionsv1.JSON { return &apiextensionsv1.JSON{Raw: []byte(s)} }

// doc is a config document from its JSON.
func doc(t *testing.T, s string) v1.ConfigDocument {
	t.Helper()
	var d v1.ConfigDocument
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func meta(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: ns} }

// roundTrip creates obj, reads it back into got and compares the specs.
func roundTrip(t *testing.T, obj, got client.Object, spec func(client.Object) any) {
	t.Helper()
	ctx := context.Background()
	if err := k8sClient.Create(ctx, obj); err != nil {
		t.Fatalf("create %s: %v", obj.GetName(), err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, obj) })
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), got); err != nil {
		t.Fatalf("get %s: %v", obj.GetName(), err)
	}
	if !equality.Semantic.DeepEqual(spec(obj), spec(got)) {
		t.Fatalf("%s did not round-trip:\nsent %+v\ngot  %+v", obj.GetName(), spec(obj), spec(got))
	}
}

func TestClusterRoundTrips(t *testing.T) {
	stop := true
	c := &v1.Cluster{
		ObjectMeta: meta("prod"),
		Spec: v1.ClusterSpec{
			Flavor: "kubernetes",
			Images: map[string]v1.Image{
				"node-metal": {Source: v1.ImageSource{OCI: "registry.site.local/chalkos/node-metal@sha256:00"}},
			},
			Configs:        []v1.ConfigRef{{Name: "prod-cluster"}},
			Secrets:        &v1.SecretsSource{SecretRef: &v1.LocalRef{Name: "prod-secrets"}},
			Rollout:        &v1.Rollout{MaxUnavailable: 1, StopOnFailure: &stop, Trial: "10m"},
			RotationPolicy: &v1.RotationPolicy{Auto: true},
			Paused:         true,
		},
	}
	roundTrip(t, c, &v1.Cluster{}, func(o client.Object) any { return o.(*v1.Cluster).Spec })

	// The status subresource takes the pinned images and the trust.
	ctx := context.Background()
	at := metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	c.Status = v1.ClusterStatus{
		Images: map[string]v1.ResolvedImage{"node-metal": {Reference: "registry.site.local/chalkos/node-metal:v1", Digest: "sha256:00", ResolvedAt: &at}},
		Trust: &v1.ClusterTrust{Generation: 3, CAFingerprints: []string{"aa"},
			Expiries: []v1.CAExpiry{{Target: "prod/ca", NotAfter: at, RenewAt: at}}},
	}
	if err := k8sClient.Status().Update(ctx, c); err != nil {
		t.Fatalf("update the status: %v", err)
	}
	var got v1.Cluster
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(c), &got); err != nil {
		t.Fatal(err)
	}
	if !equality.Semantic.DeepEqual(got.Status.Images, c.Status.Images) || !equality.Semantic.DeepEqual(got.Status.Trust, c.Status.Trust) {
		t.Fatalf("status did not round-trip: %+v", got.Status)
	}
}

func TestMachinePoolRoundTrips(t *testing.T) {
	p := &v1.MachinePool{
		ObjectMeta: meta("prod-workers"),
		Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "prod"},
			ImageName:  "k8s-kvm",
			Configs:    []v1.ConfigRef{{Name: "prod-workers"}},
			Rollout:    &v1.Rollout{MaxUnavailable: 2},
			NodeTemplate: []v1.ConfigDocument{doc(t, `{"apiVersion":"storage.chalkos.dev/v1alpha1","kind":"SystemDisk",`+
				`"metadata":{"name":"system"},"spec":{"disk":{"path":"${machine.spec.facts.rootDisk}"}}}`),
				// Names may hold any text, and metadata any fields: chalkctl renders them, and the
				// API server keeps them as written.
				doc(t, `{"apiVersion":"chalkos.dev/v1alpha1","kind":"Node","metadata":{"name":"${machine.metadata.name}/data",`+
					`"note":"kept"},"spec":{"labels":{"rack":"${string(machine.spec.facts.rack)}"}}}`)},
			Machines: map[string]v1.MachineSettings{
				"node1": {Address: "192.168.1.11", Facts: raw(`{"rootDisk":"/dev/vda","rack":7}`)},
				"node2": {Address: "192.168.1.12", Locked: true},
			},
		},
	}
	roundTrip(t, p, &v1.MachinePool{}, func(o client.Object) any { return o.(*v1.MachinePool).Spec })

	// The status subresource takes the pool's conditions.
	ctx := context.Background()
	p.Status = v1.MachinePoolStatus{ObservedGeneration: 1, Conditions: []metav1.Condition{{
		Type: v1.ConditionReady, Status: metav1.ConditionTrue, Reason: "Ready", LastTransitionTime: metav1.Now(),
	}}}
	if err := k8sClient.Status().Update(ctx, p); err != nil {
		t.Fatalf("update the status: %v", err)
	}
	var got v1.MachinePool
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(p), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.ObservedGeneration != 1 || len(got.Status.Conditions) != 1 {
		t.Fatalf("status did not round-trip: %+v", got.Status)
	}
}

func TestMachineRoundTrips(t *testing.T) {
	m := &v1.Machine{
		ObjectMeta: meta("prod-workers-7xk2p"),
		Spec: v1.MachineSpec{
			ClusterRef: v1.LocalRef{Name: "prod"},
			PoolRef:    v1.LocalRef{Name: "prod-workers"},
			MachineSettings: v1.MachineSettings{
				Address: "10.244.3.17",
				Facts:   raw(`{"rootDisk":"/dev/vda","disks":["/dev/vdb","/dev/vdc"],"gpu":{"count":2}}`),
				Configs: []v1.ConfigRef{{Name: "prod-workers-7xk2p"}},
			},
		},
	}
	roundTrip(t, m, &v1.Machine{}, func(o client.Object) any { return o.(*v1.Machine).Spec })

	// The status subresource takes the controller's view.
	ctx := context.Background()
	m.Status = v1.MachineStatus{
		Phase:              v1.MachineRunning,
		ObservedGeneration: 1,
		OS: &v1.MachineOS{Fingerprint: "sha256:aa", RootHash: "bb", StagedRootHash: "dd", TrustGeneration: 7,
			CertificateNotAfter: &metav1.Time{Time: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}},
		Config: &v1.MachineConfigVersions{Running: "sha256:cc", Desired: "sha256:cc"},
		Conditions: []metav1.Condition{{
			Type: v1.ConditionUpToDate, Status: metav1.ConditionTrue, Reason: "Converged",
			LastTransitionTime: metav1.Now(),
		}},
	}
	if err := k8sClient.Status().Update(ctx, m); err != nil {
		t.Fatalf("update the status: %v", err)
	}
	var got v1.Machine
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(m), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != v1.MachineRunning || got.Status.ObservedGeneration != 1 || got.Status.OS.StagedRootHash != "dd" ||
		!got.Status.OS.CertificateNotAfter.Equal(m.Status.OS.CertificateNotAfter) || len(got.Status.Conditions) != 1 {
		t.Fatalf("status did not round-trip: %+v", got.Status)
	}
}

func TestMachineConfigRoundTrips(t *testing.T) {
	c := &v1.MachineConfig{
		ObjectMeta: meta("prod-cluster"),
		Spec: v1.MachineConfigSpec{Documents: []v1.ConfigDocument{
			doc(t, `{"apiVersion":"chalkos.dev/v1alpha1","kind":"Endpoint","metadata":{"name":"api"},"spec":{"addresses":["10.0.0.1"]}}`),
			doc(t, `{"apiVersion":"chalkos.dev/v1alpha1","kind":"Node","metadata":{"name":"default"}}`),
		}},
	}
	roundTrip(t, c, &v1.MachineConfig{}, func(o client.Object) any { return o.(*v1.MachineConfig).Spec })
}

func TestValidationRefuses(t *testing.T) {
	pool := func(mut func(*v1.MachinePool)) client.Object {
		p := &v1.MachinePool{
			ObjectMeta: meta("pool"),
			Spec:       v1.MachinePoolSpec{ClusterRef: v1.LocalRef{Name: "prod"}, ImageName: "node-metal"},
		}
		mut(p)
		return p
	}
	for _, tc := range []struct {
		name string
		obj  client.Object
		want string
	}{
		{"a name with upper case", &v1.MachineConfig{ObjectMeta: meta("Bad_Name"), Spec: v1.MachineConfigSpec{Documents: []v1.ConfigDocument{
			doc(t, `{"apiVersion":"chalkos.dev/v1alpha1","kind":"Node","metadata":{"name":"default"}}`)}}}, "metadata.name"},
		{"a pool without imageName", pool(func(p *v1.MachinePool) { p.Spec.ImageName = "" }), "spec.imageName"},
		{"a pool without clusterRef", pool(func(p *v1.MachinePool) { p.Spec.ClusterRef.Name = "" }), "spec.clusterRef.name"},
		{"a bad machine name", pool(func(p *v1.MachinePool) {
			p.Spec.Machines = map[string]v1.MachineSettings{"Node_1": {}}
		}), "machine names"},
		{"a template document without kind", pool(func(p *v1.MachinePool) {
			p.Spec.NodeTemplate = []v1.ConfigDocument{doc(t, `{"apiVersion":"chalkos.dev/v1alpha1","metadata":{"name":"x"}}`)}
		}), "spec.nodeTemplate[0].kind"},
		{"a template document without metadata", pool(func(p *v1.MachinePool) {
			p.Spec.NodeTemplate = []v1.ConfigDocument{doc(t, `{"apiVersion":"chalkos.dev/v1alpha1","kind":"Node"}`)}
		}), "spec.nodeTemplate[0].metadata"},
		{"a machine without poolRef", &v1.Machine{ObjectMeta: meta("m"), Spec: v1.MachineSpec{ClusterRef: v1.LocalRef{Name: "prod"}}}, "spec.poolRef.name"},
		{"a machine without clusterRef", &v1.Machine{ObjectMeta: meta("m"), Spec: v1.MachineSpec{PoolRef: v1.LocalRef{Name: "pool"}}}, "spec.clusterRef.name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := k8sClient.Create(context.Background(), tc.obj)
			if err == nil {
				_ = k8sClient.Delete(context.Background(), tc.obj)
				t.Fatal("the API server took it")
			}
			if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an invalid error that names %q", err, tc.want)
			}
		})
	}
}

// TestMachineClusterRefIsImmutable refuses to move a Machine to another cluster.
func TestMachineClusterRefIsImmutable(t *testing.T) {
	ctx := context.Background()
	m := &v1.Machine{ObjectMeta: meta("moved"), Spec: v1.MachineSpec{ClusterRef: v1.LocalRef{Name: "prod"}, PoolRef: v1.LocalRef{Name: "pool"}}}
	if err := k8sClient.Create(ctx, m); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(ctx, m) })
	m.Spec.ClusterRef.Name = "edge"
	if err := k8sClient.Update(ctx, m); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "clusterRef is immutable") {
		t.Fatalf("update = %v, want clusterRef is immutable", err)
	}
}

// create creates obj and deletes it when the test ends.
func create(t *testing.T, obj client.Object) {
	t.Helper()
	if err := k8sClient.Create(context.Background(), obj); err != nil {
		t.Fatalf("create %s: %v", obj.GetName(), err)
	}
	t.Cleanup(func() { _ = k8sClient.Delete(context.Background(), obj) })
}

// refused checks that the API server refused obj as invalid with an error that names want.
func refused(t *testing.T, obj client.Object, want string) {
	t.Helper()
	err := k8sClient.Create(context.Background(), obj)
	if err == nil {
		_ = k8sClient.Delete(context.Background(), obj)
	}
	if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), want) {
		t.Fatalf("create %s = %v, want an invalid error that names %q", obj.GetName(), err, want)
	}
}

// The API server refuses a Provision of both a pool and a cluster, one of a cluster with
// replicas, one of a pool without them and a changed poolRef; /scale reads and sets replicas.
func TestProvisionRules(t *testing.T) {
	ctx := context.Background()
	three := int32(3)
	provision := func(name string, spec api.ProvisionSpec) *api.Provision {
		spec.ClassRef = v1.LocalRef{Name: "c"}
		return &api.Provision{ObjectMeta: meta(name), Spec: spec}
	}
	refused(t, provision("both", api.ProvisionSpec{PoolRef: &v1.LocalRef{Name: "p"}, ClusterRef: &v1.LocalRef{Name: "k"}}),
		"exactly one of poolRef and clusterRef")
	refused(t, provision("lb", api.ProvisionSpec{ClusterRef: &v1.LocalRef{Name: "k"}, Replicas: &three}),
		"replicas needs a poolRef")
	refused(t, provision("unscaled", api.ProvisionSpec{PoolRef: &v1.LocalRef{Name: "p"}}),
		"a Provision of a pool needs replicas")
	create(t, provision("api", api.ProvisionSpec{ClusterRef: &v1.LocalRef{Name: "k"}}))

	p := provision("workers", api.ProvisionSpec{PoolRef: &v1.LocalRef{Name: "p"}, Replicas: &three})
	create(t, p)
	moved := p.DeepCopy()
	moved.Spec.PoolRef = &v1.LocalRef{Name: "other"}
	if err := k8sClient.Update(ctx, moved); !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("move the pool = %v", err)
	}
	scale := &autoscalingv1.Scale{}
	if err := k8sClient.SubResource("scale").Get(ctx, p, scale); err != nil || scale.Spec.Replicas != 3 {
		t.Fatalf("get scale = %+v, %v", scale, err)
	}
	scale.Spec.Replicas = 1
	if err := k8sClient.SubResource("scale").Update(ctx, p, client.WithSubResourceBody(scale)); err != nil {
		t.Fatal(err)
	}
	if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(p), p); err != nil || *p.Spec.Replicas != 1 {
		t.Fatalf("replicas after scale = %v, %v", p.Spec.Replicas, err)
	}
}

// The API server refuses an Endpoint whose address is no IP address, and takes IPv4 and IPv6.
func TestEndpointAddressesAreIPs(t *testing.T) {
	e := &v1.Endpoint{ObjectMeta: meta("api"), Spec: v1.EndpointSpec{
		ClusterRef: v1.LocalRef{Name: "k"}, Name: "api", Addresses: []string{"api.example"}}}
	refused(t, e, "addresses are IP addresses")
	e.Spec.Addresses = []string{"172.18.255.10", "fd00::10"}
	create(t, e)
}

// A ProvisionClass resource has exactly one of template and externalRef.
func TestProvisionClassRules(t *testing.T) {
	refused(t, &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: "bad"}, Spec: api.ProvisionClassSpec{
		Resources: []api.ProvisionResource{{ID: "a"}}}}, "exactly one of template and externalRef")
}

// The API server refuses what only chalkctl reads, an image without a source and a MachineConfig
// without documents, each with one cause: its message at its field, after the value when the
// field is a string.
func TestCELRefusals(t *testing.T) {
	cluster := func(name string, mut func(*v1.ClusterSpec)) client.Object {
		c := &v1.Cluster{ObjectMeta: meta(name)}
		mut(&c.Spec)
		return c
	}
	const chalkctlFile = "file is read by chalkctl; use chalkctl cluster import, which moves "
	for _, tc := range []struct {
		name         string
		obj          client.Object
		field, cause string
	}{
		{"files of a cluster", cluster("files", func(s *v1.ClusterSpec) { s.Files = []string{"cluster/*.yaml"} }),
			"spec.files", "files is resolved by chalkctl; use chalkctl cluster import"},
		{"files of a pool", &v1.MachinePool{ObjectMeta: meta("files"), Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "prod"}, ImageName: "node-metal", Files: []string{"pool.yaml"}}},
			"spec.files", "files is resolved by chalkctl; use chalkctl cluster import"},
		{"files of a pool's machine", &v1.MachinePool{ObjectMeta: meta("machine-files"), Spec: v1.MachinePoolSpec{
			ClusterRef: v1.LocalRef{Name: "prod"}, ImageName: "node-metal",
			Machines: map[string]v1.MachineSettings{"node1": {Files: []string{"nodes/node1.yaml"}}}}},
			"spec.machines[node1].files", "files is resolved by chalkctl; use chalkctl cluster import"},
		{"files of a Machine", &v1.Machine{ObjectMeta: meta("files"), Spec: v1.MachineSpec{
			ClusterRef: v1.LocalRef{Name: "prod"}, PoolRef: v1.LocalRef{Name: "pool"},
			MachineSettings: v1.MachineSettings{Files: []string{"node.yaml"}}}},
			"spec.files", "files is resolved by chalkctl; use chalkctl cluster import"},
		{"an image directory", cluster("directory", func(s *v1.ClusterSpec) {
			s.Images = map[string]v1.Image{"a": {Source: v1.ImageSource{Directory: "images/a"}}}
		}), "spec.images[a].source.directory", `"images/a": directory is read by chalkctl; push the image with chalkbuild push and name its oci reference`},
		{"an image without a source", cluster("nosource", func(s *v1.ClusterSpec) {
			s.Images = map[string]v1.Image{"a": {}}
		}), "spec.images[a].source", "oci names the image's reference in a registry"},
		{"a secrets file", cluster("secrets-file", func(s *v1.ClusterSpec) {
			s.Secrets = &v1.SecretsSource{File: &v1.SecretsFile{Path: "secrets.yaml"}}
		}), "spec.secrets.file", chalkctlFile + "the secrets file into a Secret"},
		// --8<-- [start:refusal]
		{"a bootstrap client file", cluster("bootstrap-file", func(s *v1.ClusterSpec) {
			s.BootstrapClients = []v1.BootstrapClient{{File: &v1.BootstrapClientFile{Path: "client.pem"}}}
		}), "spec.bootstrapClients[0].file", chalkctlFile + "it into a kubernetes.io/tls Secret"},
		// --8<-- [end:refusal]
		{"a MachineConfig without documents", &v1.MachineConfig{ObjectMeta: meta("empty")},
			"spec.documents", "documents holds one config document at least"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := k8sClient.Create(context.Background(), tc.obj)
			if err == nil {
				_ = k8sClient.Delete(context.Background(), tc.obj)
				t.Fatal("the API server took it")
			}
			var status apierrors.APIStatus
			if !errors.As(err, &status) || !apierrors.IsInvalid(err) || status.Status().Details == nil {
				t.Fatalf("got %v, want an invalid error", err)
			}
			causes := status.Status().Details.Causes
			want := metav1.StatusCause{Type: metav1.CauseTypeFieldValueInvalid, Field: tc.field, Message: "Invalid value: " + tc.cause}
			if len(causes) != 1 || causes[0] != want {
				t.Fatalf("causes %+v, want [%+v]", causes, want)
			}
		})
	}
}
