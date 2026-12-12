package controllers_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// disruptionIs checks the Machine m's Disruption condition; a msg that is not empty must be part of
// its message.
func disruptionIs(t *testing.T, ns, m string, status metav1.ConditionStatus, reason, msg string) func() error {
	return func() error {
		return machine(t, ns, m, func(m *v1.Machine) error {
			c := meta.FindStatusCondition(m.Status.Conditions, api.ConditionDisruption)
			if c == nil || c.Status != status || c.Reason != reason || !strings.Contains(c.Message, msg) {
				return fmt.Errorf("Disruption = %+v, want %s %s %q", c, status, reason, msg)
			}
			return nil
		})
	}
}

// disruptLab creates in a new namespace the Cluster c, paused unless running, so no disrupt
// Operation starts, and the Machine m of it with the annotations, installed when installed. It
// returns the namespace.
func disruptLab(t *testing.T, installed bool, annotations map[string]string) string {
	t.Helper()
	ns := namespace(t)
	c := clusterObj("c")
	c.Spec.Paused = true
	create(t, ns, c)
	m := machineOf("m", "p", v1.MachineSettings{})
	if !installed {
		m.Annotations = annotations
		create(t, ns, m)
		return ns
	}
	create(t, ns, m)
	setMachine(t, ns, "m", func(m *v1.Machine) { m.Status.OS = &v1.MachineOS{RootHash: strings.Repeat("ab", 32)} })
	if len(annotations) > 0 {
		annotate(t, ns, annotations, nil)
	}
	return ns
}

// annotate sets the annotations on the Machine m, "" removes one, and has change change it too.
func annotate(t *testing.T, ns string, annotations map[string]string, change func(*v1.Machine)) {
	t.Helper()
	update(t, ns, "m", &v1.Machine{}, func(m *v1.Machine) {
		for k, v := range annotations {
			if v == "" {
				delete(m.Annotations, k)
				continue
			}
			metav1.SetMetaDataAnnotation(&m.ObjectMeta, k, v)
		}
		if change != nil {
			change(m)
		}
	})
}

// reconciled clears the Machine m's request and gives it an address in one change, and waits for
// the Machine reconciler to have read the address: the disruption step ran by then too.
func reconciled(t *testing.T, ns string) {
	t.Helper()
	annotate(t, ns, map[string]string{api.AnnotationDisrupt: ""}, func(m *v1.Machine) { m.Spec.Address = "192.0.2.1:50000" })
	eventually(t, func() error {
		return machine(t, ns, "m", func(m *v1.Machine) error {
			return condition(m.Status.Conditions, v1.ConditionAddressKnown, metav1.ConditionTrue, controllers.ReasonAddress)
		})
	})
}

// requested annotates the Machine m with a disrupt request, waits for the Operation m-disrupt the
// Machine reconciler creates for it, and sets the Operation's status with status. It returns the
// Operation's UID.
func requested(t *testing.T, ns string, status func(*v1.Operation)) types.UID {
	t.Helper()
	annotate(t, ns, map[string]string{disrupt: "fw"}, nil)
	var o v1.Operation
	eventually(t, func() error { return get(t, ns, "m-disrupt", &o) })
	if err := setStatus(t, ns, "m-disrupt", status); err != nil {
		t.Fatal(err)
	}
	return o.UID
}

// disruptOpIs checks the Operation m-disrupt: it exists unless uid is "gone", and it is another
// Operation than one of the uid when other.
func disruptOpIs(t *testing.T, ns string, uid types.UID, other bool) func() error {
	return func() error {
		var o v1.Operation
		err := get(t, ns, "m-disrupt", &o)
		switch {
		case uid == "gone":
			if !apierrors.IsNotFound(err) {
				return fmt.Errorf("the Operation stays: %v", err)
			}
			return nil
		case err != nil:
			return err
		case other && o.UID == uid:
			return fmt.Errorf("the Operation %s was not created again", uid)
		case !other && uid != "" && o.UID != uid:
			return fmt.Errorf("the Operation was created again")
		}
		return nil
	}
}

const disrupt = api.AnnotationDisrupt

// TestDisruptionStep drives the Machine reconciler's disruption step through its table, with the
// Operation's status written by hand on a paused cluster, where no Operation starts.
func TestDisruptionStep(t *testing.T) {
	t.Run("never installed", func(t *testing.T) {
		ns := disruptLab(t, false, map[string]string{disrupt: "fw"})
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionApproved, "the node is not installed: nothing to hold"))
		if err := disruptOpIs(t, ns, "gone", false)(); err != nil {
			t.Fatal(err)
		}
		annotate(t, ns, map[string]string{disrupt: ""}, nil)
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionFalse, controllers.DisruptionDone, ""))
	})
	for name, key := range map[string]string{"installed": disrupt, "class request": api.AnnotationDisruptRequested} {
		t.Run(name, func(t *testing.T) {
			ns := disruptLab(t, true, map[string]string{key: "fw"})
			eventually(t, disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionPending, "Operation m-disrupt"))
			var o v1.Operation
			if err := get(t, ns, "m-disrupt", &o); err != nil {
				t.Fatal(err)
			}
			if o.Spec.Disrupt == nil || o.Spec.Disrupt.Name != "m" || o.Labels[controllers.LabelMachine] != "m" ||
				o.Labels[ops.LabelCreatedBy] != ops.CreatedBy || len(o.OwnerReferences) != 1 || o.OwnerReferences[0].Name != "c" {
				t.Fatalf("Operation %+v", o.ObjectMeta)
			}
			eventually(t, func() error {
				return eventNote(t, ns, "m", "DisruptionRequested", "fw; Operation m-disrupt holds the node")
			})
			if name != "installed" {
				return
			}
			// Cleared while it waits in the queue.
			annotate(t, ns, map[string]string{disrupt: ""}, nil)
			eventually(t, disruptOpIs(t, ns, "gone", false))
			eventually(t, disruptionIs(t, ns, "m", metav1.ConditionFalse, controllers.DisruptionCancelled, ""))
			eventually(t, func() error { return event(t, ns, "m", "DisruptionCancelled") })
		})
	}
	t.Run("cleared while running", func(t *testing.T) {
		ns := disruptLab(t, true, nil)
		uid := requested(t, ns, func(o *v1.Operation) {
			o.Status.Phase, o.Status.Started, o.Status.Last = v1.OperationRunning, &metav1.Time{Time: time.Now()}, "n2: beforeReboot action drain"
		})
		const holds = "Operation m-disrupt holds the node: n2: beforeReboot action drain"
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionPending, holds))
		reconciled(t, ns)
		if err := disruptOpIs(t, ns, uid, false)(); err != nil {
			t.Fatal(err)
		}
		if err := disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionPending, holds)(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("retry wait", func(t *testing.T) {
		ns := disruptLab(t, true, nil)
		requested(t, ns, func(o *v1.Operation) {
			o.Status.Phase, o.Status.Started = v1.OperationPaused, &metav1.Time{Time: time.Now()}
			o.Status.Retry = &v1.OperationRetry{At: metav1.Now(), Error: "the gate quorum denied the hold"}
		})
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionPending, "the gate quorum denied the hold"))
		eventually(t, func() error { return event(t, ns, "m", "DisruptionHeldBack") })
	})
	t.Run("refused", func(t *testing.T) {
		ns := disruptLab(t, true, nil)
		uid := requested(t, ns, func(o *v1.Operation) {
			o.Status.Phase, o.Status.Finished = v1.OperationFailed, &metav1.Time{Time: time.Now().Add(-time.Minute)}
		})
		eventually(t, disruptOpIs(t, ns, uid, true))
	})
	// The request that stands once the Operation succeeded is a new one.
	t.Run("new request after done", func(t *testing.T) {
		ns := disruptLab(t, true, nil)
		uid := requested(t, ns, func(o *v1.Operation) {
			now := metav1.Now()
			o.Status.Phase, o.Status.Finished = v1.OperationSucceeded, &now
			o.Status.Disruption = &v1.OperationDisruption{Approved: &now, Returned: &now}
		})
		eventually(t, disruptOpIs(t, ns, uid, true))
	})
	// The Operation records its success before it writes the Machine: a controller that stopped
	// between the two leaves the Machine True, which the step ends from the Operation.
	t.Run("succeeded before the Machine was written", func(t *testing.T) {
		ns := disruptLab(t, true, nil)
		requested(t, ns, func(o *v1.Operation) {
			o.Status.Phase, o.Status.Started = v1.OperationRunning, &metav1.Time{Time: time.Now()}
		})
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionPending, "holds the node"))
		setMachine(t, ns, "m", func(m *v1.Machine) {
			meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: api.ConditionDisruption, Status: metav1.ConditionTrue,
				Reason: controllers.DisruptionReturning, Message: "the request cleared"})
		})
		annotate(t, ns, map[string]string{disrupt: ""}, nil)
		const done = "the node came back and was released"
		if err := setStatus(t, ns, "m-disrupt", func(o *v1.Operation) {
			now := metav1.Now()
			o.Status.Phase, o.Status.Finished = v1.OperationSucceeded, &now
			meta.SetStatusCondition(&o.Status.Conditions, metav1.Condition{Type: v1.ConditionProgressing, Status: metav1.ConditionFalse,
				Reason: ops.ReasonDone, Message: done})
		}); err != nil {
			t.Fatal(err)
		}
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionFalse, controllers.DisruptionDone, done))
		eventually(t, func() error { return eventNote(t, ns, "m", "DisruptionDone", done) })
	})
	// Approve writes the Machine before it stamps the Operation: a controller that stopped between
	// the two leaves an approval only the Machine shows, which Recover stamps once.
	t.Run("approval shown before the stamp", func(t *testing.T) {
		ns := disruptLab(t, true, nil)
		requested(t, ns, func(o *v1.Operation) {
			o.Status.Phase, o.Status.Started = v1.OperationRunning, &metav1.Time{Time: time.Now()}
		})
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionPending, "holds the node"))
		op, m := types.NamespacedName{Namespace: ns, Name: "m-disrupt"}, types.NamespacedName{Namespace: ns, Name: "m"}
		if at, err := controllers.RecoverApproval(t.Context(), k8sClient, op, m); err != nil || !at.IsZero() {
			t.Fatalf("a Pending Machine recovered %v, %v", at, err)
		}
		setMachine(t, ns, "m", func(m *v1.Machine) {
			meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: api.ConditionDisruption, Status: metav1.ConditionTrue,
				Reason: controllers.DisruptionApproved, Message: "the node is held; the infrastructure may interrupt it: fw"})
		})
		annotate(t, ns, map[string]string{disrupt: ""}, nil)
		first, err := controllers.RecoverApproval(t.Context(), k8sClient, op, m)
		if err != nil || first.IsZero() {
			t.Fatalf("recovered %v, %v", first, err)
		}
		again, err := controllers.RecoverApproval(t.Context(), k8sClient, op, m)
		var o v1.Operation
		if gerr := get(t, ns, "m-disrupt", &o); gerr != nil || err != nil || !again.Equal(first) ||
			o.Status.Disruption == nil || o.Status.Disruption.Approved == nil || !o.Status.Disruption.Approved.Time.Equal(first) {
			t.Fatalf("again %v (%v), first %v; status.disruption %+v (%v)", again, err, first, o.Status.Disruption, gerr)
		}
	})
	t.Run("member being replaced", func(t *testing.T) {
		ns := disruptLab(t, true, nil)
		replicas := int32(1)
		p := &api.Provision{ObjectMeta: metav1.ObjectMeta{Name: "w"}, Spec: api.ProvisionSpec{
			ClassRef: v1.LocalRef{Name: "none"}, PoolRef: &v1.LocalRef{Name: "p"}, Replicas: &replicas, Paused: true}}
		create(t, ns, p)
		eventually(t, func() error {
			if err := get(t, ns, "w", p); err != nil {
				return err
			}
			p.Status.Members = []api.ProvisionMember{{Name: "m", State: api.MemberRunning, ReplaceReason: "the host is retired"}}
			return k8sClient.Status().Update(t.Context(), p)
		})
		annotate(t, ns, map[string]string{disrupt: "fw"}, func(m *v1.Machine) { metav1.SetMetaDataLabel(&m.ObjectMeta, api.LabelProvision, "w") })
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionPending, "the member is being replaced"))
		if err := disruptOpIs(t, ns, "gone", false)(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("released cluster", func(t *testing.T) {
		ns := disruptLab(t, true, nil)
		releaseCluster(t, ns)
		annotate(t, ns, map[string]string{disrupt: "fw"}, nil)
		eventually(t, disruptionIs(t, ns, "m", metav1.ConditionTrue, controllers.DisruptionPending, "the controller released the cluster"))
		if err := disruptOpIs(t, ns, "gone", false)(); err != nil {
			t.Fatal(err)
		}
	})
}

// A disruption of an installed node runs end to end: the request makes the controller hold the
// node and approve it; once the request cleared, the node is released, the Operation succeeds with
// a token the cluster's record took too, and the Lease is free again.
func TestDisruptAMachineEndToEnd(t *testing.T) {
	ns := namespace(t)
	secrets := nodetest.Secrets(t, "c")
	tag, _ := nodetest.Image(t, nodetest.RootHash)
	n := nodetest.Booted(t, secrets, "n1", version(t, restingDocs(tag)), tag, restingDocs(tag))
	installCluster(t, ns, tag, secrets, v1.MachineSettings{Address: n.Addr}, false)
	atRest(t, ns)
	eventually(t, func() error {
		return machine(t, ns, "n1", func(m *v1.Machine) error {
			if m.Status.OS == nil || m.Status.OS.RootHash == "" {
				return fmt.Errorf("not read yet: %+v", m.Status.OS)
			}
			return nil
		})
	})
	update(t, ns, "n1", &v1.Machine{}, func(m *v1.Machine) { metav1.SetMetaDataAnnotation(&m.ObjectMeta, disrupt, "firmware: bmc 2.14") })
	eventually(t, disruptionIs(t, ns, "n1", metav1.ConditionTrue, controllers.DisruptionApproved, "firmware: bmc 2.14"))
	eventually(t, phaseOf(t, ns, "n1-disrupt", v1.OperationRunning, ops.ReasonRunning))
	update(t, ns, "n1", &v1.Machine{}, func(m *v1.Machine) { delete(m.Annotations, disrupt) })
	eventually(t, disruptionIs(t, ns, "n1", metav1.ConditionFalse, controllers.DisruptionDone, ""))
	eventually(t, phaseOf(t, ns, "n1-disrupt", v1.OperationSucceeded, ops.ReasonDone))
	var o v1.Operation
	if err := get(t, ns, "n1-disrupt", &o); err != nil || o.Status.Fence == "" || o.Status.Disruption == nil ||
		o.Status.Disruption.Approved == nil || o.Status.Disruption.Returned == nil || o.Status.Disruption.Record == nil {
		t.Fatalf("status %+v, %v", o.Status, err)
	}
	var cl v1.Cluster
	if err := get(t, ns, "c", &cl); err != nil || cl.Status.Run == nil || cl.Status.Run.Fence != o.Status.Fence {
		t.Fatalf("the cluster's record: %+v, %v; the Operation took %s", cl.Status.Run, err, o.Status.Fence)
	}
	var lease coordinationv1.Lease
	if err := get(t, ns, enginekube.LeaseName("c"), &lease); err != nil || lease.Spec.HolderIdentity != nil {
		t.Fatalf("Lease %+v, %v", lease.Spec, err)
	}
	for _, reason := range []string{"DisruptionRequested", "DisruptionApproved", "DisruptionReturned", "DisruptionDone"} {
		eventually(t, func() error { return event(t, ns, "n1", reason) })
	}
}
