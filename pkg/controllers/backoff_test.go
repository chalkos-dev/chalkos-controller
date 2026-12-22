package controllers

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// TestBackoff: the wait is Retry after the first failure, then as long as the node has been
// unreachable, up to Observe.
func TestBackoff(t *testing.T) {
	r := &MachineReconciler{Timing: Timing{Retry: 30 * time.Second, Observe: 2 * time.Minute}}
	unreachableFor := func(d time.Duration) *v1.Machine {
		m := &v1.Machine{}
		meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: v1.ConditionReady, Status: metav1.ConditionFalse, Reason: ReasonUnreachable,
			LastTransitionTime: metav1.NewTime(time.Now().Add(-d))})
		return m
	}
	if got := r.backoff(&v1.Machine{}, v1.ConditionReady, ReasonUnreachable); got != 30*time.Second {
		t.Errorf("first failure: %s, want 30s", got)
	}
	if got := r.backoff(unreachableFor(time.Second), v1.ConditionReady, ReasonUnreachable); got != 30*time.Second {
		t.Errorf("unreachable for 1s: %s, want 30s", got)
	}
	if got := r.backoff(unreachableFor(70*time.Second), v1.ConditionReady, ReasonUnreachable); got < 70*time.Second || got > 71*time.Second {
		t.Errorf("unreachable for 70s: %s, want about 70s", got)
	}
	if got := r.backoff(unreachableFor(time.Hour), v1.ConditionReady, ReasonUnreachable); got != 2*time.Minute {
		t.Errorf("unreachable for 1h: %s, want 2m", got)
	}
	if got := r.backoff(unreachableFor(time.Hour), v1.ConditionReady, ReasonOtherNode); got != 30*time.Second {
		t.Errorf("another reason: %s, want 30s", got)
	}
}
