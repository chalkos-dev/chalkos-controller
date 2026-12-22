//go:build e2e

// Package e2e runs against the kind cluster that nix run .#e2e creates with the KubeVirt example's
// run.sh. The cluster has KubeVirt, CDI, cloud-provider-kind, the controller and the example's
// classes. Tests wait for state in the API and never for a fixed time.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// ns is the namespace of the KubeVirt example, which the tests use.
const ns = "prod"

// example is the directory of the KubeVirt example, whose cluster the tests apply.
const example = "../../examples/kubevirt"

var k8s client.Client

func TestMain(m *testing.M) {
	// The clients' logs are not useful here. Without a logger, controller-runtime prints a stack
	// trace.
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

// kustomize renders the kustomization of dir with kubectl kustomize and returns its objects.
func kustomize(t *testing.T, dir string) []*unstructured.Unstructured {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "kubectl", "kustomize", dir).Output()
	if err != nil {
		t.Fatalf("kubectl kustomize %s: %v", dir, err)
	}
	return decode(t, out)
}

// read returns the objects of the YAML file.
func read(t *testing.T, path string) []*unstructured.Unstructured {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return decode(t, raw)
}

// decode returns the objects of the YAML documents of raw.
func decode(t *testing.T, raw []byte) []*unstructured.Unstructured {
	t.Helper()
	var objs []*unstructured.Unstructured
	dec := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
			return objs
		} else if err != nil {
			t.Fatal(err)
		}
		if len(u.Object) > 0 {
			objs = append(objs, u)
		}
	}
}

// apply applies the objects with server-side apply.
func apply(t *testing.T, objs []*unstructured.Unstructured) {
	t.Helper()
	for _, u := range objs {
		if err := k8s.Apply(t.Context(), client.ApplyConfigurationFromUnstructured(u), client.FieldOwner("e2e"), client.ForceOwnership); err != nil {
			t.Fatalf("apply %s %s: %v", u.GetKind(), u.GetName(), err)
		}
	}
}

// waitFor calls check every 5 s until it returns nil. After timeout it fails the test with the last
// error. It logs each new error, so the log of a long wait shows the progress.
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

// running returns the names of the pool's Machines. It returns an error unless there are want of
// them and all run their desired config.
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

// clusterReady returns an error until the Cluster prod is Ready and has been bootstrapped.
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

// removed returns an error while the Machine or the VirtualMachine called name exists, or while the
// Cluster prod has not retired the name.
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

// kubeconfig applies the example's Operation prod-kubeconfig, which runs the kubeconfig operation
// of the k8s flavor. It returns the admin kubeconfig that the Operation wrote to a Secret.
func kubeconfig(t *testing.T) []byte {
	t.Helper()
	apply(t, read(t, example+"/cluster/kubeconfig.yaml"))
	waitFor(t, 5*time.Minute, "Operation prod-kubeconfig", func(ctx context.Context) error {
		var o v1.Operation
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: "prod-kubeconfig"}, &o); err != nil {
			return err
		}
		if o.Status.Phase != v1.OperationSucceeded {
			return fmt.Errorf("phase %s", o.Status.Phase)
		}
		return nil
	})
	var s corev1.Secret
	if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "prod-kubeconfig"}, &s); err != nil {
		t.Fatal(err)
	}
	return s.Data["kubeconfig"]
}

// nodes returns the sorted names of the chalkos cluster's Ready Kubernetes nodes.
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

// gone returns an error while an object of the kind exists in the namespace.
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

// annotate sets the annotation on the Machine, or removes it if value is empty.
func annotate(t *testing.T, machine, key, value string) {
	t.Helper()
	var v any = value
	if value == "" {
		v = nil
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{key: v}}})
	if err != nil {
		t.Fatal(err)
	}
	m := &v1.Machine{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: machine}}
	if err := k8s.Patch(t.Context(), m, client.RawPatch(types.MergePatchType, patch)); err != nil {
		t.Fatalf("annotate Machine %s with %s=%q: %v", machine, key, value, err)
	}
}

// machineCondition returns an error unless the Machine's condition typ has the given reason.
func machineCondition(ctx context.Context, machine, typ, reason string) error {
	var m v1.Machine
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: machine}, &m); err != nil {
		return err
	}
	c := meta.FindStatusCondition(m.Status.Conditions, typ)
	if c == nil || c.Reason != reason {
		return fmt.Errorf("Machine %s: %s %+v, want reason %s", machine, typ, c, reason)
	}
	return nil
}

// vmHost returns the kind node that the machine's VMI runs on.
func vmHost(t *testing.T, machine string) string {
	t.Helper()
	vmi := &unstructured.Unstructured{}
	vmi.SetAPIVersion("kubevirt.io/v1")
	vmi.SetKind("VirtualMachineInstance")
	if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: machine}, vmi); err != nil {
		t.Fatal(err)
	}
	host, _, _ := unstructured.NestedString(vmi.Object, "status", "nodeName")
	if host == "" {
		t.Fatalf("VMI %s runs on no node", machine)
	}
	return host
}

// kubectl runs kubectl against the kind cluster from KUBECONFIG and returns its combined output.
func kubectl(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "kubectl", args...).CombinedOutput()
	return string(out), err
}
