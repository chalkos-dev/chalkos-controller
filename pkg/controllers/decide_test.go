package controllers

import (
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// decided runs the reconciler's decision for the Cluster c with these members and a run manager
// that has not started. It returns how soon the reconciler looks again and the Progressing
// condition.
func decided(t *testing.T, members []runs.Member) (time.Duration, *metav1.Condition) {
	t.Helper()
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	c := &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "c"}}
	cl := fake.NewClientBuilder().WithScheme(s).WithObjects(c).WithStatusSubresource(&v1.Cluster{}).Build()
	r := &ClusterReconciler{Client: cl, SecretReader: cl, Runs: &runs.Manager[runs.Job]{}, RetryAfter: time.Minute, Resync: time.Hour}
	after, err := r.decide(t.Context(), c, nil, members)
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Get(t.Context(), client.ObjectKeyFromObject(c), c); err != nil {
		t.Fatal(err)
	}
	return after, meta.FindStatusCondition(c.Status.Conditions, v1.ConditionProgressing)
}

// If the run manager refuses a start, for example because it is not running yet, the reconciler
// tries again soon.
func TestARefusedStartIsTriedAgain(t *testing.T) {
	after, p := decided(t, []runs.Member{{Name: "n1", Reached: true, Config: "v1", DesiredConfig: "v2", Image: "h", DesiredImage: "h"}})
	if after != startRetry || p == nil || p.Status != metav1.ConditionFalse || p.Reason != runs.ReasonConfigDrift {
		t.Errorf("after %s, Progressing %+v", after, p)
	}
}

// While a node's desired image or config is unknown, for example because the registry does not
// answer, the controller neither starts nor stops a run. It looks again after readRetry.
func TestAnUnknownDesiredValueDecidesNothing(t *testing.T) {
	after, p := decided(t, []runs.Member{
		{Name: "n1", Reached: true, Config: "v1", DesiredConfig: "v2", Image: "h", DesiredImage: "h"},
		{Name: "n2", Reached: true, Config: "v1", Image: "h", DesiredImage: "h"},
	})
	if after != readRetry || p == nil || p.Status != metav1.ConditionFalse || p.Reason != ReasonDesiredUnknown || p.Message != "the desired image or config of n2 is not known yet; the controller decides once it is" {
		t.Errorf("after %s, Progressing %+v", after, p)
	}
}
