//go:build e2e

// Package e2e runs against the kind cluster that nix run .#e2e makes: KubeVirt, CDI,
// cloud-provider-kind and the controller. Tests wait on the API, never on sleeps.
package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// ns is the namespace the tests work in.
const ns = "e2e"

var k8s client.Client

func TestMain(m *testing.M) {
	// The clients log nothing worth reading; without a logger controller-runtime prints a stack.
	log.SetLogger(logr.Discard())
	scheme := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(scheme), v1.AddToScheme(scheme), api.AddToScheme(scheme)); err != nil {
		panic(err)
	}
	cfg, err := ctrl.GetConfig()
	if err == nil {
		k8s, err = client.New(cfg, client.Options{Scheme: scheme})
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2e: run it through nix run .#e2e:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// apply applies every document of the file with server-side apply, after replacing each key of
// replace with its value.
func apply(t *testing.T, path string, replace map[string]string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range replace {
		raw = bytes.ReplaceAll(raw, []byte(k), []byte(v))
	}
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		if len(u.Object) == 0 {
			continue
		}
		if err := k8s.Apply(t.Context(), client.ApplyConfigurationFromUnstructured(u), client.FieldOwner("e2e"), client.ForceOwnership); err != nil {
			t.Fatalf("apply %s %s: %v", u.GetKind(), u.GetName(), err)
		}
	}
}

// waitFor polls check every 5 s until it returns nil, and fails the test with its last error
// after timeout. It logs each new error, so a long wait shows where it stands.
func waitFor(t *testing.T, timeout time.Duration, what string, check func(context.Context) error) {
	t.Helper()
	var last error
	err := wait.PollUntilContextTimeout(t.Context(), 5*time.Second, timeout, true, func(ctx context.Context) (bool, error) {
		err := check(ctx)
		if err != nil && (last == nil || err.Error() != last.Error()) {
			t.Logf("%s: %v", what, err)
		}
		last = err
		return err == nil, nil
	})
	if err != nil {
		t.Fatalf("%s: %v (last: %v)", what, err, last)
	}
}

// running are the names of the pool's Machines, once there are want of them and each runs the
// config it should; it fails while any Machine of the pool does not.
func running(ctx context.Context, pool string, want int) ([]string, error) {
	var l v1.MachineList
	if err := k8s.List(ctx, &l, client.InNamespace(ns)); err != nil {
		return nil, err
	}
	var names []string
	for _, m := range l.Items {
		if m.Spec.PoolRef.Name != pool {
			continue
		}
		if m.Status.Phase != v1.MachineRunning || !meta.IsStatusConditionTrue(m.Status.Conditions, v1.ConditionUpToDate) {
			return nil, fmt.Errorf("Machine %s: phase %s", m.Name, m.Status.Phase)
		}
		names = append(names, m.Name)
	}
	if len(names) != want {
		return nil, fmt.Errorf("pool %s: %d Machines run, want %d", pool, len(names), want)
	}
	slices.Sort(names)
	return names, nil
}

// clusterReady fails until the Cluster prod is Ready and its bootstrap ran.
func clusterReady(ctx context.Context) error {
	var c v1.Cluster
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: "prod"}, &c); err != nil {
		return err
	}
	for _, t := range []string{v1.ConditionReady, v1.ConditionInitialized} {
		if !meta.IsStatusConditionTrue(c.Status.Conditions, t) {
			return fmt.Errorf("Cluster prod: %s %+v", t, meta.FindStatusCondition(c.Status.Conditions, t))
		}
	}
	return nil
}

// removed fails while the machine's Machine or VirtualMachine exists, or while the Cluster prod
// has not retired its name.
func removed(ctx context.Context, name string) error {
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &v1.Machine{}); !apierrors.IsNotFound(err) {
		return fmt.Errorf("Machine %s: still there (%v)", name, err)
	}
	vm := &unstructured.Unstructured{}
	vm.SetAPIVersion("kubevirt.io/v1")
	vm.SetKind("VirtualMachine")
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, vm); !apierrors.IsNotFound(err) {
		return fmt.Errorf("VirtualMachine %s: still there (%v)", name, err)
	}
	var c v1.Cluster
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: "prod"}, &c); err != nil {
		return err
	}
	if c.Status.Trust == nil || !slices.Contains(c.Status.Trust.Retired, name) {
		return fmt.Errorf("Cluster prod has not retired %s", name)
	}
	return nil
}

// kubeconfig runs the k8s flavor's kubeconfig operation through an Operation and returns the
// admin kubeconfig it wrote into a Secret.
func kubeconfig(t *testing.T) []byte {
	t.Helper()
	op := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "fleet.chalkos.dev/v1alpha1", "kind": "Operation",
		"metadata": map[string]any{"name": "e2e-kubeconfig", "namespace": ns},
		"spec": map[string]any{"clusterRef": map[string]any{"name": "prod"}, "run": map[string]any{
			"operation": "k8s/kubeconfig", "args": map[string]any{"user": "e2e", "validity": "2h"},
			"outputs": map[string]any{"kubeconfig": map[string]any{"secret": map[string]any{"name": "e2e-kubeconfig"}}}}},
	}}
	if err := k8s.Apply(t.Context(), client.ApplyConfigurationFromUnstructured(op), client.FieldOwner("e2e")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Minute, "Operation e2e-kubeconfig", func(ctx context.Context) error {
		var o v1.Operation
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: "e2e-kubeconfig"}, &o); err != nil {
			return err
		}
		if o.Status.Phase != v1.OperationSucceeded {
			return fmt.Errorf("phase %s", o.Status.Phase)
		}
		return nil
	})
	var s corev1.Secret
	if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "e2e-kubeconfig"}, &s); err != nil {
		t.Fatal(err)
	}
	return s.Data["kubeconfig"]
}

// nodes are the names of the chalkos cluster's Ready Kubernetes nodes, sorted.
func nodes(ctx context.Context, c client.Client) ([]string, error) {
	var l corev1.NodeList
	if err := c.List(ctx, &l); err != nil {
		return nil, err
	}
	var out []string
	for _, n := range l.Items {
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
				out = append(out, n.Name)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// gone fails while an object of the kind exists in the namespace.
func gone(ctx context.Context, apiVersion, kind string) error {
	l := &unstructured.UnstructuredList{}
	l.SetAPIVersion(apiVersion)
	l.SetKind(kind)
	if err := k8s.List(ctx, l, client.InNamespace(ns)); err != nil {
		return err
	}
	if n := len(l.Items); n > 0 {
		return fmt.Errorf("%d %s left, such as %s", n, kind, l.Items[0].GetName())
	}
	return nil
}
