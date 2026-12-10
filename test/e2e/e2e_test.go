//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"testing"
	"time"

	autoscalingv1 "k8s.io/api/autoscaling/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// timeSync is the document the config change adds to every node's config.
var timeSync = func() v1.ConfigDocument {
	var d v1.ConfigDocument
	if err := json.Unmarshal([]byte(`{"apiVersion": "time.chalkos.dev/v1alpha1", "kind": "TimeSync", "metadata": {"name": "default"},
		"spec": {"servers": [{"host": "ptbtime1.ptb.de"}, {"host": "ptbtime2.ptb.de"}]}}`), &d); err != nil {
		panic(err)
	}
	return d
}()

// TestProvisionedCluster applies a Cluster, its two pools and three Provisions of the example
// classes, and checks that the controller makes a Kubernetes cluster whose API answers through
// the load balancer's Endpoint. Then it scales the workers up and down, replaces the worker,
// rolls a config change through both pools, and deletes everything.
func TestProvisionedCluster(t *testing.T) {
	apply(t, "testdata/cluster.yaml", nil)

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

	// Each step works on the cluster the step before left, so a failed step ends the test.
	if !t.Run("scale the workers", func(t *testing.T) {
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

	if !t.Run("replace the worker", func(t *testing.T) {
		old := workers[0]
		var m v1.Machine
		if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: ns, Name: old}, &m); err != nil {
			t.Fatal(err)
		}
		patch := client.MergeFrom(m.DeepCopy())
		metav1.SetMetaDataAnnotation(&m.ObjectMeta, api.AnnotationReplace, "true")
		if err := k8s.Patch(t.Context(), &m, patch); err != nil {
			t.Fatal(err)
		}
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
		waitNodes(t, prod, []string{cps[0], workers[0]})
	}) {
		return
	}

	if !t.Run("roll a config change through both pools", func(t *testing.T) {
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
			// The same machines run the change: nothing was replaced.
			if want := slices.Sorted(maps.Keys(before)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
				return fmt.Errorf("Machines %v, want %v", got, want)
			}
			return nil
		})
		waitNodes(t, prod, []string{cps[0], workers[0]})
	}) {
		return
	}

	t.Run("delete", func(t *testing.T) {
		// The whole cluster goes, so its Machines skip the remove phase and its Endpoint is no
		// longer held.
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

// scale sets the Provision's replicas through its scale subresource, as kubectl scale does.
func scale(t *testing.T, provision string, replicas int32) {
	t.Helper()
	p := &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: provision, Namespace: ns}}
	s := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: replicas}}
	if err := k8s.SubResource("scale").Update(t.Context(), p, client.WithSubResourceBody(s)); err != nil {
		t.Fatalf("scale %s to %d: %v", provision, replicas, err)
	}
}

// desired are the desired config versions of the namespace's Machines by name.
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

// waitNodes waits until the chalkos cluster's Ready Kubernetes nodes, read through the load
// balancer, are want.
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
