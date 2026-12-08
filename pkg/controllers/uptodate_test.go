package controllers

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

func TestUpToDate(t *testing.T) {
	for name, tc := range map[string]struct {
		running, desired string
		status           metav1.ConditionStatus
		reason           string
	}{
		"not read": {"", "d1", metav1.ConditionUnknown, ReasonNotObserved},
		"the same": {"d1", "d1", metav1.ConditionTrue, ReasonUpToDate},
		"drift":    {"d0", "d1", metav1.ConditionFalse, ReasonConfigDrift},
	} {
		m := &v1.Machine{Status: v1.MachineStatus{Config: &v1.MachineConfigVersions{Running: tc.running, Desired: tc.desired}}}
		meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: v1.ConditionReady, Status: metav1.ConditionTrue, Reason: ReasonReachable})
		if c := upToDate(m); c.Type != v1.ConditionUpToDate || c.Status != tc.status || c.Reason != tc.reason {
			t.Errorf("%s: UpToDate = %+v", name, c)
		}
		// A node the controller does not reach runs what it last read, or something else.
		meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: v1.ConditionReady, Status: metav1.ConditionFalse, Reason: ReasonUnreachable})
		if c := upToDate(m); c.Status != metav1.ConditionUnknown || c.Reason != ReasonNotObserved {
			t.Errorf("%s, unreachable: UpToDate = %+v", name, c)
		}
	}
}

// A node that runs another image than its pool's is not up to date, whatever its config; an
// image not known yet leaves the config to decide.
func TestUpToDateComparesImages(t *testing.T) {
	m := &v1.Machine{Status: v1.MachineStatus{
		OS:     &v1.MachineOS{RootHash: strings.Repeat("ab", 32), DesiredRootHash: strings.Repeat("cd", 32)},
		Config: &v1.MachineConfigVersions{Running: "d1", Desired: "d1"},
	}}
	meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: v1.ConditionReady, Status: metav1.ConditionTrue, Reason: ReasonReachable})
	if c := upToDate(m); c.Status != metav1.ConditionFalse || c.Reason != ReasonImageDrift {
		t.Errorf("another image: UpToDate = %+v", c)
	}
	m.Status.OS.DesiredRootHash = ""
	if c := upToDate(m); c.Status != metav1.ConditionTrue || c.Reason != ReasonUpToDate {
		t.Errorf("image unknown: UpToDate = %+v", c)
	}
	m.Status.OS.DesiredRootHash = m.Status.OS.RootHash
	if c := upToDate(m); c.Status != metav1.ConditionTrue || c.Reason != ReasonUpToDate {
		t.Errorf("same image: UpToDate = %+v", c)
	}
}

// TestDesiredKnown leaves UpToDate to the Cluster reconciler while it says why the desired
// version is unknown.
func TestDesiredKnown(t *testing.T) {
	m := &v1.Machine{Status: v1.MachineStatus{Config: &v1.MachineConfigVersions{Desired: "d1"}}}
	if desiredKnown(m) {
		t.Error("known without an UpToDate condition")
	}
	meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: v1.ConditionUpToDate, Status: metav1.ConditionUnknown, Reason: ReasonNotObserved})
	if !desiredKnown(m) {
		t.Error("unknown after the Cluster reconciler set it")
	}
	meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: v1.ConditionUpToDate, Status: metav1.ConditionUnknown, Reason: ReasonSecretSources})
	if desiredKnown(m) {
		t.Error("known while a Secret source does not resolve")
	}
}
