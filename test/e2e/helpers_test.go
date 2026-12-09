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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// ns is the namespace the tests work in.
const ns = "e2e"

var k8s client.Client

func TestMain(m *testing.M) {
	scheme := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(scheme), v1.AddToScheme(scheme)); err != nil {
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

// machinePhase is the Machine's phase, or an error.
func machinePhase(ctx context.Context, name string) (v1.MachinePhase, error) {
	var m v1.Machine
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, &m); err != nil {
		return "", err
	}
	return m.Status.Phase, nil
}

// launcherIP is the pod IP of the VM's running virt-launcher.
func launcherIP(ctx context.Context, vm string) (string, error) {
	var pods corev1.PodList
	if err := k8s.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels{"kubevirt.io": "virt-launcher", "vm.kubevirt.io/name": vm}); err != nil {
		return "", err
	}
	for _, p := range pods.Items {
		if p.Status.Phase == corev1.PodRunning && p.Status.PodIP != "" {
			return p.Status.PodIP, nil
		}
	}
	return "", fmt.Errorf("no running virt-launcher of %s yet", vm)
}
