package controllers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// leaseFree checks that no one holds the Lease of the cluster. The engine writes a run's end into
// status.run before the run releases the Lease, so a test that waited for that end polls the Lease.
func leaseFree(t *testing.T, ns, cluster string) func() error {
	return func() error {
		var lease coordinationv1.Lease
		if err := get(t, ns, enginekube.LeaseName(cluster), &lease); err != nil {
			return err
		}
		if lease.Spec.HolderIdentity != nil {
			return fmt.Errorf("held: %+v", lease.Spec)
		}
		return nil
	}
}

// runOf checks the Cluster c's status.run.
func runOf(t *testing.T, ns string, check func(run *v1.ClusterRun) error) func() error {
	return func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		if c.Status.Run == nil {
			return fmt.Errorf("no run; conditions %+v", c.Status.Conditions)
		}
		if err := check(c.Status.Run); err != nil {
			return fmt.Errorf("%w; record %s", err, recordOf(c.Status.Run))
		}
		return nil
	}
}

// recordOf is the JSON of run's record, for messages.
func recordOf(run *v1.ClusterRun) string {
	if run.Record == nil {
		return "none"
	}
	return string(run.Record.Raw)
}

// progressing checks the Cluster c's Progressing condition.
func progressing(t *testing.T, ns string, status metav1.ConditionStatus, reason, msg string) func() error {
	return func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		p := meta.FindStatusCondition(c.Status.Conditions, v1.ConditionProgressing)
		if p == nil || p.Status != status || p.Reason != reason || !strings.Contains(p.Message, msg) {
			return fmt.Errorf("Progressing = %+v", p)
		}
		return nil
	}
}

// driftingCluster creates in ns the cluster c of a node n1 that runs another config than its
// desired one, paused when paused.
func driftingCluster(t *testing.T, ns string, paused bool) {
	t.Helper()
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n := nodetest.Delivered(t, secrets, "n1", "sha256:old", tag, nodetest.SystemDisk+"---\n"+nodetest.Network)
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n.Addr}, paused)
}

// desiredOf waits until the controller knows n1's desired config and image, and what it runs,
// and returns the Machine.
func desiredOf(t *testing.T, ns string) v1.Machine {
	t.Helper()
	var m v1.Machine
	eventually(t, func() error {
		return machine(t, ns, "n1", func(got *v1.Machine) error {
			if got.Status.Config == nil || got.Status.Config.Desired == "" || got.Status.Config.Running == "" || got.Status.OS == nil || got.Status.OS.DesiredRootHash == "" {
				return fmt.Errorf("status %+v", got.Status)
			}
			m = *got
			return nil
		})
	})
	return m
}

// setRun writes rec, planned from target, into the Cluster c's status.run.
func setRun(t *testing.T, ns string, rec *engine.Record, target string) {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	// The reconciler writes the Cluster's conditions meanwhile, so a write may conflict.
	eventually(t, func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		c.Status.Run = enginekube.Summary(rec, raw, 1, target)
		return k8sClient.Status().Update(t.Context(), &c)
	})
}

// A node that runs another config than its desired one gets it in a run of the controller under
// the cluster's Lease: the run's record says it succeeded, the Machine says where the node
// stands and that it is up to date, and the Lease is free again.
func TestAConfigDriftIsDelivered(t *testing.T) {
	ns := namespace(t)
	driftingCluster(t, ns, false)
	eventually(t, runOf(t, ns, func(run *v1.ClusterRun) error {
		if run.Kind != "deliver" || run.State != "Succeeded" || !strings.HasPrefix(run.Executor, runs.ExecutorPrefix) || run.Fence == "" || run.Target == "" {
			return fmt.Errorf("run %s %s %s by %s", run.ID, run.Kind, run.State, run.Executor)
		}
		return nil
	}))
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.Update == nil || m.Status.Update.State != "Done" || m.Status.Phase != v1.MachineRunning {
				return fmt.Errorf("update %+v, phase %s", m.Status.Update, m.Status.Phase)
			}
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionTrue, "UpToDate")
		})
	})
	eventually(t, progressing(t, ns, metav1.ConditionFalse, runs.ReasonUpToDate, ""))
	eventually(t, leaseFree(t, ns, "c"))
	eventually(t, func() error { return event(t, ns, "c", "RunStarted") })
	eventually(t, func() error { return event(t, ns, "c", "RunSucceeded") })
}

// A Machine whose node a run changed is up to date as soon as the run succeeded: the run's end
// has the controller read the node again rather than wait for its next observe, which in
// observeHourly is an hour away.
func TestAMachineIsUpToDateOnceItsRunSucceeded(t *testing.T) {
	useEnv(t)
	ns := observeHourly
	t.Cleanup(func() { emptyObserveHourly(t) })
	driftingCluster(t, ns, false)
	eventually(t, runOf(t, ns, func(run *v1.ClusterRun) error {
		if run.State != "Succeeded" {
			return fmt.Errorf("run %s %s", run.ID, run.State)
		}
		return nil
	}))
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionUpToDate, metav1.ConditionTrue, controllers.ReasonUpToDate)
		})
	})
}

// emptyObserveHourly deletes what a test made in observeHourly and waits until it is gone, so the
// next test there, as under -count=2, starts from an empty namespace. The Cluster goes first:
// a deleted Machine whose Cluster is gone drops its finalizer at once.
func emptyObserveHourly(t *testing.T) {
	ctx, ns := context.Background(), client.InNamespace(observeHourly)
	for _, kind := range []struct {
		obj  client.Object
		list client.ObjectList
	}{
		{&v1.Cluster{}, &v1.ClusterList{}},
		{&v1.MachinePool{}, &v1.MachinePoolList{}},
		{&v1.MachineConfig{}, &v1.MachineConfigList{}},
		{&v1.Machine{}, &v1.MachineList{}},
		{&v1.Operation{}, &v1.OperationList{}},
		{&corev1.Secret{}, &corev1.SecretList{}},
		{&coordinationv1.Lease{}, &coordinationv1.LeaseList{}},
	} {
		if err := k8sClient.DeleteAllOf(ctx, kind.obj, ns); err != nil {
			t.Errorf("delete the %T of %s: %v", kind.obj, observeHourly, err)
			continue
		}
		err := wait.PollUntilContextTimeout(ctx, 20*time.Millisecond, 30*time.Second, true, func(ctx context.Context) (bool, error) {
			if err := k8sClient.List(ctx, kind.list, ns); err != nil {
				return false, err
			}
			return meta.LenList(kind.list) == 0, nil
		})
		if err != nil {
			t.Errorf("the %T of %s are not gone: %v", kind.obj, observeHourly, err)
		}
	}
}

// A paused cluster starts no run.
func TestAPausedClusterRunsNothing(t *testing.T) {
	ns := namespace(t)
	driftingCluster(t, ns, true)
	eventually(t, progressing(t, ns, metav1.ConditionFalse, runs.ReasonPaused, "paused"))
	var c v1.Cluster
	if err := get(t, ns, "c", &c); err != nil || c.Status.Run != nil {
		t.Errorf("a paused cluster ran: %+v, %v", c.Status.Run, err)
	}
}

// While chalkctl --here holds the cluster's Lease the controller runs nothing and says who holds
// it; once the Lease is free, it runs.
func TestALeaseHeldElsewhereWaits(t *testing.T) {
	ns := namespace(t)
	now := metav1.NewMicroTime(time.Now())
	create(t, ns, &coordinationv1.Lease{
		ObjectMeta: metav1.ObjectMeta{Name: enginekube.LeaseName("c")},
		Spec:       coordinationv1.LeaseSpec{HolderIdentity: ptr.To("chalkctl/alice@x1"), LeaseDurationSeconds: ptr.To[int32](3600), RenewTime: &now, AcquireTime: &now},
	})
	driftingCluster(t, ns, false)
	eventually(t, progressing(t, ns, metav1.ConditionFalse, controllers.ReasonLeaseHeld, "chalkctl/alice@x1"))
	update(t, ns, enginekube.LeaseName("c"), &coordinationv1.Lease{}, func(l *coordinationv1.Lease) { l.Spec.HolderIdentity = nil })
	eventually(t, runOf(t, ns, func(run *v1.ClusterRun) error {
		if run.State != "Succeeded" {
			return fmt.Errorf("run %s %s %s by %s", run.ID, run.Kind, run.State, run.Executor)
		}
		return nil
	}))
}

// The manager's client reads Leases past its cache: a cache would watch every Lease in the
// cluster, such as every node's, and Release would read a copy that can lag behind the Lease
// Acquire just took. The manager here is never started, so only a read past its cache succeeds.
func TestLeasesAreReadPastTheCache(t *testing.T) {
	ns := namespace(t)
	create(t, ns, &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: enginekube.LeaseName("c")}})
	mgr, err := ctrl.NewManager(testEnv.Config, ctrl.Options{Scheme: k8sClient.Scheme(),
		Metrics: metricsserver.Options{BindAddress: "0"}, Client: controllers.ClientOptions()})
	if err != nil {
		t.Fatal(err)
	}
	var lease coordinationv1.Lease
	if err := mgr.GetClient().Get(t.Context(), client.ObjectKey{Namespace: ns, Name: enginekube.LeaseName("c")}, &lease); err != nil {
		t.Fatalf("read the Lease: %v", err)
	}
}

// A run the controller left unfinished, as when its pod died, is resumed from status.run under
// the next token, with its ID.
func TestAnUnfinishedRunIsResumed(t *testing.T) {
	ns := namespace(t)
	driftingCluster(t, ns, true)
	// While the cluster is paused, the desired versions are known and nothing runs.
	m := desiredOf(t, ns)
	desired := m.Status.Config.Desired
	target := runs.TargetOf([]runs.Member{{Name: "n1", DesiredConfig: desired, DesiredImage: m.Status.OS.DesiredRootHash}})
	started := time.Now().UTC().Add(-time.Minute)
	setRun(t, ns, &engine.Record{
		APIVersion: engine.APIVersion, ID: "c-20261208-3", Cluster: "c", Kind: engine.KindDeliver, Executor: runs.ExecutorPrefix + "old-pod",
		Fence: engine.RecordFence{Cluster: "c", Generation: 3, Executor: runs.ExecutorPrefix + "old-pod"}, State: engine.Running,
		Started: started, Updated: started,
		Inputs:   engine.Inputs{Command: runs.Command, Nodes: []string{"n1"}, MaxUnavailable: 1, Documents: map[string]string{"n1": desired}},
		Policies: map[string]engine.PolicySelection{"": {Source: "running"}},
		Plan: []engine.Stage{{Stage: "deliver", Delivery: engine.DeliveryLive, State: engine.Running, Waves: [][]string{{"n1"}},
			Nodes: map[string]*engine.NodeRecord{"n1": {State: engine.Pending}}}},
	}, target)
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.Paused = false })
	eventually(t, runOf(t, ns, func(run *v1.ClusterRun) error {
		got, _, err := enginekube.Record(run)
		if err != nil {
			return err
		}
		if run.ID != "c-20261208-3" || run.State != "Succeeded" || run.Fence != "c/4" || len(got.Resumes) != 1 {
			return fmt.Errorf("run %+v, resumes %+v", run, got.Resumes)
		}
		return nil
	}))
	eventually(t, func() error {
		return eventNote(t, ns, "c", "RunResumed", "resuming run c-20261208-3 (deliver) of 1 node, 0 done")
	})
}

// setOlderRun saves a run of the controller as a controller did whose engine wrote v1alpha1.
func setOlderRun(t *testing.T, ns, state, target string) {
	t.Helper()
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	raw := fmt.Sprintf(`{"apiVersion": "engine.chalkos.dev/v1alpha1", "id": "c-20261208-7", "cluster": "c", "kind": "deliver",
		"executor": "controller/old-pod", "fence": {"cluster": "c", "generation": 7, "executor": "controller/old-pod"},
		"state": %q, "started": %[2]q, "updated": %[2]q}`, state, at.Format(time.RFC3339))
	eventually(t, func() error {
		var c v1.Cluster
		if err := get(t, ns, "c", &c); err != nil {
			return err
		}
		c.Status.Run = &v1.ClusterRun{ID: "c-20261208-7", Kind: "deliver", Executor: "controller/old-pod", Fence: "c/7", State: state,
			Target: target, Version: 1, Record: &apiextensionsv1.JSON{Raw: []byte(raw)}}
		return k8sClient.Status().Update(t.Context(), &c)
	})
}

// deliveredAbove checks for a new run that succeeded under the token after the older run's.
func deliveredAbove(run *v1.ClusterRun) error {
	if _, _, err := enginekube.Record(run); err != nil {
		return err
	}
	if run.ID == "c-20261208-7" || run.State != "Succeeded" || run.Fence != "c/8" {
		return fmt.Errorf("run %s %s %s", run.ID, run.State, run.Fence)
	}
	return nil
}

// After an upgrade of the controller, a finished run in the engine's older schema does not keep it
// from the cluster's next run, which takes the token above the older one's.
func TestARunFollowsAnOlderRecord(t *testing.T) {
	ns := namespace(t)
	driftingCluster(t, ns, true)
	desiredOf(t, ns)
	setOlderRun(t, ns, "Succeeded", "sha256:older")
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.Paused = false })
	eventually(t, runOf(t, ns, deliveredAbove))
}

// An unfinished run in the older schema is not resumed: the controller says so until the operator
// marks it abandoned, and then delivers in a run of its own.
func TestAnOlderUnfinishedRunWaitsForTheOperator(t *testing.T) {
	ns := namespace(t)
	driftingCluster(t, ns, true)
	m := desiredOf(t, ns)
	setOlderRun(t, ns, "Stopped", runs.TargetOf([]runs.Member{{Name: "n1", DesiredConfig: m.Status.Config.Desired, DesiredImage: m.Status.OS.DesiredRootHash}}))
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.Paused = false })
	eventually(t, progressing(t, ns, metav1.ConditionFalse, runs.ReasonNotResumable, "run c-20261208-7 is unfinished (Stopped) and cannot be resumed"))
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) {
		c.Annotations = map[string]string{controllers.AnnotationAbandonRun: "c-20261208-7"}
	})
	eventually(t, runOf(t, ns, deliveredAbove))
}

// An unfinished run chalkctl left is neither resumed nor replaced: the controller says so until
// the operator marks it abandoned, and then delivers in a run of its own.
func TestAForeignRunWaitsForTheOperator(t *testing.T) {
	ns := namespace(t)
	driftingCluster(t, ns, true)
	desiredOf(t, ns)
	at := time.Now().UTC().Add(-time.Minute)
	setRun(t, ns, &engine.Record{
		APIVersion: engine.APIVersion, ID: "c-20261208-7", Cluster: "c", Kind: engine.KindDeliver, Executor: "chalkctl/alice@x1",
		Fence: engine.RecordFence{Cluster: "c", Generation: 2, Executor: "chalkctl/alice@x1"}, State: engine.Failed, Started: at, Updated: at,
	}, "")
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { c.Spec.Paused = false })
	eventually(t, progressing(t, ns, metav1.ConditionFalse, runs.ReasonForeignRun, "run c-20261208-7 of chalkctl/alice@x1 is unfinished"))
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) {
		c.Annotations = map[string]string{controllers.AnnotationAbandonRun: "c-20261208-7"}
	})
	eventually(t, runOf(t, ns, func(run *v1.ClusterRun) error {
		if run.ID == "c-20261208-7" || run.State != "Succeeded" || !strings.HasPrefix(run.Executor, runs.ExecutorPrefix) {
			return fmt.Errorf("run %s %s %s by %s", run.ID, run.Kind, run.State, run.Executor)
		}
		return nil
	}))
}

// A bring-up's report of a joined node sets the Joined condition on its Machine, which a
// replacement's member waits for; a node of no Machine is skipped.
func TestABringUpRecordsJoined(t *testing.T) {
	ns := namespace(t)
	create(t, ns, machineOf("n1", "p", v1.MachineSettings{Address: "10.0.0.1"}))
	c := clusterObj("c")
	c.Namespace = ns
	joined := (&controllers.Runner{Client: k8sClient}).Joined(c)
	joined(t.Context(), "n1")
	joined(t.Context(), "gone")
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, api.ConditionJoined, metav1.ConditionTrue, "Joined")
		})
	})
}
