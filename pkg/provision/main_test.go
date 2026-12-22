package provision_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kubernetes-sigs/kro/pkg/graphengine/compiler"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

var (
	k8sClient       client.Client
	discoveryClient discovery.DiscoveryInterface
	live            *provision.Engine

	// envOnce starts the envtest API server for the first test that needs it.
	envOnce sync.Once
	envErr  error
	// stopEnv stops the API server once the tests have run.
	stopEnv func() error
)

// TestMain stops the envtest API server if a test started it.
func TestMain(m *testing.M) {
	code := m.Run()
	if stopEnv != nil {
		_ = stopEnv()
	}
	os.Exit(code)
}

// useEnv starts an API server on its first call and builds an Engine that uses its discovery. The
// API server has the controller's CRDs and stubs of KubeVirt's. If it does not start, t fails.
// Tests that use k8sClient call useEnv through ns. The other tests run without an API server.
func useEnv(t testing.TB) {
	t.Helper()
	envOnce.Do(func() { envErr = startEnv() })
	if envErr != nil {
		t.Fatal(envErr)
	}
}

// liveEngine returns the Engine whose compiler uses the discovery of the envtest API server.
func liveEngine(t testing.TB) *provision.Engine {
	t.Helper()
	useEnv(t)
	return live
}

func startEnv() error {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		return errors.New("KUBEBUILDER_ASSETS is not set: run the tests in nix develop")
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd"), filepath.Join("..", "..", "test", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	// As in pkg/controllers, a Nix build's sandbox has no default route from which to pick an
	// address to advertise.
	args := env.ControlPlane.GetAPIServer().Configure()
	args.Set("advertise-address", "127.0.0.1")
	args.Set("endpoint-reconciler-type", "none")
	cfg, err := env.Start()
	if err == nil {
		err = setup(cfg)
	}
	if err != nil {
		_ = env.Stop()
		return err
	}
	stopEnv = env.Stop
	return nil
}

func setup(cfg *rest.Config) error {
	scheme := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(scheme), v1.AddToScheme(scheme), api.AddToScheme(scheme)); err != nil {
		return err
	}
	var err error
	if k8sClient, err = client.New(cfg, client.Options{Scheme: scheme}); err != nil {
		return err
	}
	hc, err := rest.HTTPClientFor(cfg)
	if err != nil {
		return err
	}
	if discoveryClient, err = discovery.NewDiscoveryClientForConfigAndClient(cfg, hc); err != nil {
		return err
	}
	if err := servesOpenAPI(cfg, "apis/fleet.chalkos.dev/v1alpha1", "apis/kubevirt.io/v1", "apis/cdi.kubevirt.io/v1beta1",
		"apis/test.chalkos.dev/v1", "apis/test.chalkos.dev/v1beta1"); err != nil {
		return err
	}
	c, err := compiler.NewCompiler(cfg, hc)
	if err != nil {
		return err
	}
	live = provision.NewEngine(c)
	return nil
}

// servesOpenAPI waits until the API server publishes the OpenAPI v3 schemas of the group versions.
// KRO's compiler reads them, but they only appear a moment after a CRD is established.
func servesOpenAPI(cfg *rest.Config, gvs ...string) error {
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return err
	}
	return wait.PollUntilContextTimeout(context.Background(), 100*time.Millisecond, 30*time.Second, true, func(context.Context) (bool, error) {
		paths, err := dc.OpenAPIV3().Paths()
		if err != nil {
			return false, nil
		}
		for _, gv := range gvs {
			if _, ok := paths[gv]; !ok {
				return false, nil
			}
		}
		return true, nil
	})
}
