package ops_test

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets/secretstest"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/operation"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// kubeconfigOp is alice's kubeconfig Operation of prod, which recorded the versions of ca in s.
func kubeconfigOp(t *testing.T, s clustersecrets.Secrets) ops.Op {
	t.Helper()
	v, err := operation.Versions(s, []string{"ca"})
	if err != nil {
		t.Fatal(err)
	}
	o := opOf("alice-kubeconfig", -600, v1.OperationSucceeded, ops.ReasonSucceeded)
	o.Spec = v1.OperationSpec{ClusterRef: prod, Run: &v1.RunOperation{Operation: "k8s/kubeconfig"}}
	o.Status.Materials = ops.APIVersions(v)
	return o
}

// Stale is False while the recorded versions match the store's, and True once the accept phase
// of a rotation of ca is applied, naming what ca issues from now and the rotation; a reason the
// refresh set stays while the versions still differ. An Operation without recorded versions has
// no Stale condition.
func TestStaleOf(t *testing.T) {
	s := secretstest.Cluster(t, "prod", at)
	o := kubeconfigOp(t, s)
	if st, reason, _, ok := ops.StaleOf(o, ops.VersionsNow(s, o.Status.Materials), ""); !ok || st != metav1.ConditionFalse || reason != ops.ReasonCurrent {
		t.Fatalf("before the rotation: %s %s %t", st, reason, ok)
	}
	if err := s.BeginRotation(clustersecrets.Target{Cluster: "prod", Name: "cas"}, secretstest.Declarations(), at); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordApplied(at); err != nil {
		t.Fatal(err)
	}
	now := ops.VersionsNow(s, o.Status.Materials)
	st, reason, msg, _ := ops.StaleOf(o, now, "prod/cas")
	if st != metav1.ConditionTrue || reason != ops.ReasonMaterialsChanged ||
		!strings.Contains(msg, "ca issues from "+now[0].Issuer) || !strings.Contains(msg, "(rotation prod/cas)") ||
		!strings.Contains(msg, "the outputs were issued by "+o.Status.Materials[0].Issuer) {
		t.Fatalf("after the accept: %s %s %q", st, reason, msg)
	}
	o.Stale = ops.ReasonRefreshFailed
	if _, reason, _, _ := ops.StaleOf(o, now, "prod/cas"); reason != ops.ReasonRefreshFailed {
		t.Fatalf("a failed refresh's reason: %s", reason)
	}
	o.Status.Materials = nil
	if _, _, _, ok := ops.StaleOf(o, now, ""); ok {
		t.Fatal("an Operation without versions has a Stale condition")
	}
}

// A run Operation is tracked with its versions and expiry once it recorded them; the Outputs
// guard's outputs are current again once each listed Operation is gone or no longer stale.
func TestTrackedAndOutputsCurrent(t *testing.T) {
	o := kubeconfigOp(t, secretstest.Cluster(t, "prod", at))
	expires := metav1.NewTime(at.Add(720 * time.Hour))
	o.Status.Expires = &expires
	tr, ok := ops.Tracked("site", o)
	if !ok || tr.ID != "Operation site/alice-kubeconfig" || tr.Operation != "k8s/kubeconfig" || !tr.Expires.Equal(expires.Time) || tr.Refresh != "the controller runs it again" {
		t.Fatalf("tracked %+v, %t", tr, ok)
	}
	guard := []v1.RotationGuard{{Kind: v1.GuardOutputs, Name: "outputs", Outputs: []string{"Operation site/alice-kubeconfig", "Operation site/gone"}}}
	o.Stale = ops.ReasonMaterialsChanged
	if ops.OutputsCurrent(guard, "site", []ops.Op{o}) {
		t.Fatal("a stale output counts as current")
	}
	o.Stale = ""
	if !ops.OutputsCurrent(guard, "site", []ops.Op{o}) {
		t.Fatal("refreshed and deleted outputs do not count as current")
	}
	if ops.OutputsCurrent(nil, "site", nil) {
		t.Fatal("a rotation without an Outputs guard waits for no outputs")
	}
}
