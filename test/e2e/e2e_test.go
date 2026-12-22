//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
)

// startImage and startDisk are the chalkos-k8s release before the one in the KubeVirt example's
// cluster.yaml, and its boot disk. With E2E_UPGRADE set, the cluster starts with them, and the test
// upgrades it to the example's release.
//
// Renovate updates the example's release. renovate-fixup.yml then runs
// .github/scripts/e2e-images.sh, which updates the example's boot disk, startImage, startDisk and
// docs/guides/kubevirt.md to match.
const (
	startImage = "ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-kvm:v0.9.0@sha256:03bea8826bb59ade1b9ec76d8cfb9e5ad4b985a496ab107773cdc81ed57bc8b4"
	startDisk  = "ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-kvm-disk@sha256:a0daecc7430660a66f391b9885fb18f785b8572786017cd6b15916a49613ed75"
)

// timeSync is the document that the config change adds to every node.
var timeSync = func() v1.ConfigDocument {
	var d v1.ConfigDocument
	if err := json.Unmarshal([]byte(`{"apiVersion": "time.chalkos.dev/v1alpha1", "kind": "TimeSync", "metadata": {"name": "default"},
		"spec": {"servers": [{"host": "ptbtime1.ptb.de"}, {"host": "ptbtime2.ptb.de"}]}}`), &d); err != nil {
		panic(err)
	}
	return d
}()

// TestProvisionedCluster applies the cluster of the KubeVirt example: a Cluster, its two pools and
// three Provisions that use the example's classes. It checks that the controller creates a
// Kubernetes cluster whose API answers through the load balancer's Endpoint. Then it runs these
// steps:
//
//   - scale the workers up and down
//   - drain the worker's host, so the worker is replaced on the other host
//   - hold the worker for maintenance and release it
//   - roll a config change through both pools
//   - delete everything
//
// With E2E_UPGRADE set, the cluster starts with startImage. An upgrade to the example's image then
// replaces all steps except the last.
func TestProvisionedCluster(t *testing.T) {
	upgrading := os.Getenv("E2E_UPGRADE") != ""
	objs := kustomize(t, example+"/cluster")
	image := pin(t, objs, upgrading)
	apply(t, objs)

	var cps, workers []string
	waitFor(t, 40*time.Minute, "the cluster ready", func(ctx context.Context) (err error) {
		if cps, err = running(ctx, "control-plane", 1); err != nil {
			return err
		}
		if workers, err = running(ctx, "workers", 1); err != nil {
			return err
		}
		return clusterReady(ctx)
	})
	t.Logf("control plane %v, workers %v", cps, workers)

	var ep v1.Endpoint
	if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "prod-api"}, &ep); err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig(t))
	if err != nil {
		t.Fatal(err)
	}
	if u, err := url.Parse(cfg.Host); err != nil || len(ep.Spec.Addresses) == 0 || u.Hostname() != ep.Spec.Addresses[0] || net.ParseIP(u.Hostname()) == nil {
		t.Fatalf("the kubeconfig's server %s is not the Endpoint's address %v", cfg.Host, ep.Spec.Addresses)
	}
	prod, err := client.New(cfg, client.Options{})
	if err != nil {
		t.Fatal(err)
	}
	waitNodes(t, prod, append(slices.Clone(cps), workers...))

	// Each step uses the cluster as the previous step left it, so a failed step ends the test.
	if !upgrading && !t.Run("scale the workers", func(t *testing.T) {
		scale(t, "prod-workers", 2)
		var added string
		waitFor(t, 40*time.Minute, "two workers running", func(ctx context.Context) error {
			names, err := running(ctx, "workers", 2)
			if err != nil {
				return err
			}
			added = names[slices.IndexFunc(names, func(n string) bool { return n != workers[0] })]
			return nil
		})
		waitNodes(t, prod, []string{cps[0], workers[0], added})

		// Scaling down removes the newest member.
		scale(t, "prod-workers", 1)
		waitFor(t, 20*time.Minute, added+" removed", func(ctx context.Context) error {
			if _, err := running(ctx, "workers", 1); err != nil {
				return err
			}
			return removed(ctx, added)
		})
		waitNodes(t, prod, []string{cps[0], workers[0]})
	}) {
		return
	}

	// When the worker's host is drained, kubevirt-node renders a replace request. The replacement
	// runs on the pool's other host. The drain finishes once the old VM is gone.
	if !upgrading && !t.Run("evacuate the worker's host", func(t *testing.T) {
		old := workers[0]
		host := vmHost(t, old)
		drained := make(chan string, 1)
		go func() {
			out, err := kubectl(t.Context(), "drain", host, "--ignore-daemonsets", "--delete-emptydir-data", "--timeout", "40m")
			if err != nil {
				out += err.Error()
			}
			drained <- out
		}()
		waitFor(t, 5*time.Minute, old+" asked to be replaced", func(ctx context.Context) error {
			return machineCondition(ctx, old, api.ConditionReplacement, api.ReplacementSurging)
		})
		waitFor(t, 40*time.Minute, "the replacement runs and "+old+" is removed", func(ctx context.Context) error {
			names, err := running(ctx, "workers", 1)
			if err != nil {
				return err
			}
			if names[0] == old {
				return fmt.Errorf("%s still runs", old)
			}
			if err := removed(ctx, old); err != nil {
				return err
			}
			workers = names
			return nil
		})
		out := <-drained
		t.Logf("kubectl drain %s:\n%s", host, out)
		if !strings.Contains(out, "node/"+host+" drained") {
			t.Fatalf("the drain of %s did not finish", host)
		}
		if h := vmHost(t, workers[0]); h == host {
			t.Fatalf("the replacement %s runs on the drained host %s", workers[0], host)
		}
		if out, err := kubectl(t.Context(), "uncordon", host); err != nil {
			t.Fatalf("uncordon %s: %v: %s", host, err, out)
		}
		waitNodes(t, prod, []string{cps[0], workers[0]})
	}) {
		return
	}

	// A disrupt request asks to hold the node for maintenance in place. The controller cordons and
	// drains the node and keeps the cluster's Lease while the infrastructure may take the node
	// down. It releases the node once the request clears.
	if !upgrading && !t.Run("hold the worker for maintenance", func(t *testing.T) {
		m := workers[0]
		annotate(t, m, api.AnnotationDisrupt, "e2e")
		waitFor(t, 10*time.Minute, m+" approved", func(ctx context.Context) error {
			return machineCondition(ctx, m, api.ConditionDisruption, controllers.DisruptionApproved)
		})
		var node corev1.Node
		if err := prod.Get(t.Context(), client.ObjectKey{Name: m}, &node); err != nil || !node.Spec.Unschedulable {
			t.Fatalf("Node %s: unschedulable %v, %v", m, node.Spec.Unschedulable, err)
		}
		// The holder of the Lease is controller/<pod>/<operation>#<pid>-<suffix>.
		var lease coordinationv1.Lease
		if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: enginekube.LeaseName("prod")}, &lease); err != nil ||
			!strings.Contains(ptr.Deref(lease.Spec.HolderIdentity, ""), "/"+m+"-disrupt#") {
			t.Fatalf("the Lease is held by %q (%v)", ptr.Deref(lease.Spec.HolderIdentity, ""), err)
		}
		annotate(t, m, api.AnnotationDisrupt, "")
		waitFor(t, 20*time.Minute, m+" released", func(ctx context.Context) error {
			return machineCondition(ctx, m, api.ConditionDisruption, controllers.DisruptionDone)
		})
		waitFor(t, 5*time.Minute, "Node "+m+" schedulable", func(ctx context.Context) error {
			if err := prod.Get(ctx, client.ObjectKey{Name: m}, &node); err != nil {
				return err
			}
			if node.Spec.Unschedulable {
				return errors.New("still cordoned")
			}
			return nil
		})
	}) {
		return
	}

	if !upgrading && !t.Run("roll a config change through both pools", func(t *testing.T) {
		before := desired(t)
		var mc v1.MachineConfig
		if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "cluster"}, &mc); err != nil {
			t.Fatal(err)
		}
		patch := client.MergeFrom(mc.DeepCopy())
		mc.Spec.Documents = append(mc.Spec.Documents, timeSync)
		if err := k8s.Patch(t.Context(), &mc, patch); err != nil {
			t.Fatal(err)
		}
		waitFor(t, 20*time.Minute, "every node runs the new config", func(ctx context.Context) error {
			var l v1.MachineList
			if err := k8s.List(ctx, &l, client.InNamespace(ns)); err != nil {
				return err
			}
			var got []string
			for _, m := range l.Items {
				got = append(got, m.Name)
				c := m.Status.Config
				if c == nil || c.Desired == "" || c.Desired == before[m.Name] {
					return fmt.Errorf("Machine %s: the desired config has not changed yet", m.Name)
				}
				if c.Running != c.Desired || m.Status.Phase != v1.MachineRunning || !meta.IsStatusConditionTrue(m.Status.Conditions, v1.ConditionUpToDate) {
					return fmt.Errorf("Machine %s: phase %s, runs %s, desired %s", m.Name, m.Status.Phase, c.Running, c.Desired)
				}
			}
			// The Machines must be the same as before, because a config change replaces none.
			if want := slices.Sorted(maps.Keys(before)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
				return fmt.Errorf("Machines %v, want %v", got, want)
			}
			return nil
		})
		waitNodes(t, prod, []string{cps[0], workers[0]})
	}) {
		return
	}

	if upgrading && !t.Run("upgrade the image", func(t *testing.T) {
		upgrade(t, image, []string{cps[0], workers[0]})
		waitFor(t, 10*time.Minute, "the cluster ready", clusterReady)
		start := time.Now()
		waitNodes(t, prod, []string{cps[0], workers[0]})
		t.Logf("Kubernetes nodes Ready %s after the upgrade", time.Since(start).Round(time.Second))
	}) {
		return
	}

	t.Run("delete", func(t *testing.T) {
		// The whole cluster is deleted, so the Machines skip their remove phase and the Endpoint is
		// released.
		for _, o := range []client.Object{
			&v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "prod", Namespace: ns}},
			&api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "prod-control-plane", Namespace: ns}},
			&api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "prod-workers", Namespace: ns}},
			&api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "prod-api", Namespace: ns}},
		} {
			if err := k8s.Delete(t.Context(), o); client.IgnoreNotFound(err) != nil {
				t.Fatal(err)
			}
		}
		waitFor(t, 15*time.Minute, "nothing left", func(ctx context.Context) error {
			for _, k := range [][2]string{
				{"fleet.chalkos.dev/v1alpha1", "Provision"}, {"fleet.chalkos.dev/v1alpha1", "Machine"},
				{"fleet.chalkos.dev/v1alpha1", "Endpoint"}, {"fleet.chalkos.dev/v1alpha1", "Cluster"},
				{"kubevirt.io/v1", "VirtualMachine"}, {"cdi.kubevirt.io/v1beta1", "DataVolume"},
				{"v1", "Service"}, {"v1", "PersistentVolumeClaim"},
			} {
				if err := gone(ctx, k[0], k[1]); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

// pin returns the image the example's Cluster runs. With start set, it moves the Cluster to
// startImage and the Provisions' bootDisk to startDisk.
func pin(t *testing.T, objs []*unstructured.Unstructured, start bool) string {
	t.Helper()
	var image string
	for _, o := range objs {
		var err error
		switch {
		case o.GetKind() == "Cluster":
			image, _, err = unstructured.NestedString(o.Object, "spec", "images", "k8s", "source", "oci")
			if err == nil && start {
				err = unstructured.SetNestedField(o.Object, startImage, "spec", "images", "k8s", "source", "oci")
			}
		case o.GetKind() == "Provision" && start:
			if _, ok, _ := unstructured.NestedString(o.Object, "spec", "values", "bootDisk"); ok {
				err = unstructured.SetNestedField(o.Object, "docker://"+startDisk, "spec", "values", "bootDisk")
			}
		}
		if err != nil {
			t.Fatalf("%s %s: %v", o.GetKind(), o.GetName(), err)
		}
	}
	if image == "" {
		t.Fatalf("the example's Cluster names no image k8s")
	}
	return image
}

// upgrade sets the image k8s of the Cluster prod to image. It waits until the controller's upgrade
// run has succeeded and the machines run the new image's root hash. The machines must be the same
// as before. It logs when the run starts, when each node has the new image, and the total time.
func upgrade(t *testing.T, image string, machines []string) {
	t.Helper()
	var c v1.Cluster
	if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: "prod"}, &c); err != nil {
		t.Fatal(err)
	}
	from := c.Spec.Images["k8s"].Source.OCI
	if from == image {
		t.Fatalf("the cluster starts on %s, the image it upgrades to", from)
	}
	_, digest, _ := strings.Cut(image, "@")
	var lastRun string
	if c.Status.Run != nil {
		lastRun = c.Status.Run.ID
	}
	before := map[string]string{}
	for _, name := range machines {
		var m v1.Machine
		if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: name}, &m); err != nil {
			t.Fatal(err)
		}
		if m.Status.OS == nil || m.Status.OS.RootHash == "" {
			t.Fatalf("Machine %s reports no root hash", name)
		}
		before[name] = m.Status.OS.RootHash
	}

	patch := client.MergeFrom(c.DeepCopy())
	c.Spec.Images["k8s"] = v1.Image{Source: v1.ImageSource{OCI: image}}
	// The cluster has only one control plane. Its reboot stops etcd's quorum and the API, and an
	// upgrade refuses that unless the rollout allows disruption.
	c.Spec.Rollout = &v1.Rollout{AllowDisruption: true}
	if err := k8s.Patch(t.Context(), &c, patch); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	t.Logf("upgrading from %s to %s", from, image)

	var run string
	var succeeded bool
	upgraded := map[string]bool{}
	waitFor(t, 45*time.Minute, "every node runs the new image", func(ctx context.Context) error {
		var c v1.Cluster
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: "prod"}, &c); err != nil {
			return err
		}
		if r := c.Status.Run; r != nil && r.ID != lastRun && r.Kind == string(engine.KindUpgrade) {
			if run != r.ID {
				run = r.ID
				t.Logf("run %s started %s after the change", run, time.Since(start).Round(time.Second))
			}
			if !succeeded && r.State == string(engine.Succeeded) {
				succeeded = true
				t.Logf("run %s succeeded %s after the change", run, time.Since(start).Round(time.Second))
			}
		}
		var l v1.MachineList
		if err := k8s.List(ctx, &l, client.InNamespace(ns)); err != nil {
			return err
		}
		var got []string
		var errs []error
		// Until the upgrade run starts, the Cluster's Progressing condition says why it has not,
		// for example because it failed to start. Leave out the time of the retry, because it
		// changes with each attempt.
		if run == "" {
			if p := meta.FindStatusCondition(c.Status.Conditions, v1.ConditionProgressing); p != nil {
				msg, _, _ := strings.Cut(p.Message, "; the controller tries again at")
				errs = append(errs, fmt.Errorf("Cluster prod: no upgrade run yet: %s: %s", p.Reason, msg))
			}
		}
		for _, m := range l.Items {
			got = append(got, m.Name)
			o := m.Status.OS
			switch {
			case o == nil || o.DesiredRootHash == "" || o.DesiredRootHash == before[m.Name]:
				errs = append(errs, fmt.Errorf("Machine %s: the desired image has not changed yet", m.Name))
			case o.RootHash != o.DesiredRootHash || m.Status.Phase != v1.MachineRunning || !meta.IsStatusConditionTrue(m.Status.Conditions, v1.ConditionUpToDate):
				var state string
				if u := m.Status.Update; u != nil {
					state = fmt.Sprintf("%s of run %s", strings.TrimSpace(u.State+" "+u.Step), u.Run)
				}
				errs = append(errs, fmt.Errorf("Machine %s: phase %s, runs %s, desired %s, update %s", m.Name, m.Status.Phase, o.RootHash, o.DesiredRootHash, state))
			case !upgraded[m.Name]:
				upgraded[m.Name] = true
				t.Logf("Machine %s runs the new image %s %s after the change", m.Name, o.RootHash, time.Since(start).Round(time.Second))
			}
		}
		// The Machines must be the same as before, because an upgrade replaces none.
		if want := slices.Sorted(maps.Keys(before)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			return fmt.Errorf("Machines %v, want %v", got, want)
		}
		if err := errors.Join(errs...); err != nil {
			return err
		}
		if i := c.Status.Images["k8s"]; i.Digest != digest {
			return fmt.Errorf("Cluster prod: the image k8s resolved to %s, want %s", i.Digest, digest)
		}
		if !succeeded {
			if r := c.Status.Run; r != nil {
				return fmt.Errorf("Cluster prod: no upgrade run has succeeded since the change; run %s, %s %s: %s", r.ID, r.Kind, r.State, r.Last)
			}
			return errors.New("Cluster prod: no run yet")
		}
		return nil
	})
	t.Logf("the upgrade took %s", time.Since(start).Round(time.Second))
}

// scale sets the Provision's replicas through its scale subresource, like kubectl scale.
func scale(t *testing.T, provision string, replicas int32) {
	t.Helper()
	p := &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: provision, Namespace: ns}}
	s := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: replicas}}
	if err := k8s.SubResource("scale").Update(t.Context(), p, client.WithSubResourceBody(s)); err != nil {
		t.Fatalf("scale %s to %d: %v", provision, replicas, err)
	}
}

// desired returns the desired config version of each Machine in the namespace, by name.
func desired(t *testing.T) map[string]string {
	t.Helper()
	var l v1.MachineList
	if err := k8s.List(t.Context(), &l, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, m := range l.Items {
		if m.Status.Config == nil {
			t.Fatalf("Machine %s has no config status", m.Name)
		}
		out[m.Name] = m.Status.Config.Desired
	}
	return out
}

// waitNodes waits until want are the Ready Kubernetes nodes of the chalkos cluster. It reads them
// through the load balancer.
func waitNodes(t *testing.T, prod client.Client, want []string) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	waitFor(t, 10*time.Minute, fmt.Sprintf("Kubernetes nodes %v through the load balancer", want), func(ctx context.Context) error {
		got, err := nodes(ctx, prod)
		if err != nil {
			return err
		}
		if !slices.Equal(got, want) {
			return fmt.Errorf("Ready nodes %v", got)
		}
		return nil
	})
}
