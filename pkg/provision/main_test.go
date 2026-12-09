package provision_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
	k8sClient  client.Client
	liveEngine *provision.Engine
)

// TestMain serves the controller's CRDs and the stubs of KubeVirt's for the tests that apply,
// and builds an Engine whose compiler reads that API server's discovery.
func TestMain(m *testing.M) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		os.Stderr.WriteString("KUBEBUILDER_ASSETS is not set: run the tests in nix develop\n")
		os.Exit(1)
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd"), filepath.Join("..", "..", "test", "crds")},
		ErrorIfCRDPathMissing: true,
	}
	// As in pkg/controllers: a Nix build's sandbox has no default route to advertise.
	args := env.ControlPlane.GetAPIServer().Configure()
	args.Set("advertise-address", "127.0.0.1")
	args.Set("endpoint-reconciler-type", "none")
	cfg, err := env.Start()
	if err == nil {
		err = setup(cfg)
	}
	if err != nil {
		os.Stderr.WriteString(err.Error() + "\n")
		_ = env.Stop()
		os.Exit(1)
	}
	code := m.Run()
	_ = env.Stop()
	os.Exit(code)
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
	if err := servesOpenAPI(cfg, "apis/fleet.chalkos.dev/v1alpha1", "apis/kubevirt.io/v1", "apis/cdi.kubevirt.io/v1beta1"); err != nil {
		return err
	}
	c, err := compiler.NewCompiler(cfg, hc)
	if err != nil {
		return err
	}
	liveEngine = provision.NewEngine(c)
	return nil
}

// servesOpenAPI waits until the API server publishes the OpenAPI v3 schemas of the group
// versions, which KRO's compiler reads: it publishes a CRD's a moment after the CRD is
// established.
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
