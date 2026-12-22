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
		// If the node cannot be reached, it is unknown whether it still runs what was last read.
		meta.SetStatusCondition(&m.Status.Conditions, metav1.Condition{Type: v1.ConditionReady, Status: metav1.ConditionFalse, Reason: ReasonUnreachable})
		if c := upToDate(m); c.Status != metav1.ConditionUnknown || c.Reason != ReasonNotObserved {
			t.Errorf("%s, unreachable: UpToDate = %+v", name, c)
		}
	}
}

// A node that does not run its pool's image is not up to date, even if its config is. If the pool's
// image is unknown, only the config counts.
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

// TestDesiredKnown: while the desired version is unknown, the reason from the Cluster reconciler
// must not be replaced by a comparison.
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

// short keeps 12 hex characters of a version, root hash or digest, and the algorithm of a digest.
func TestShort(t *testing.T) {
	hex := strings.Repeat("0123456789ab", 6)
	for in, want := range map[string]string{
		hex:             "0123456789ab…",
		"sha256:" + hex: "sha256:0123456789ab…",
		"v1":            "v1",
		"sha256:abc":    "sha256:abc",
	} {
		if got := short(in); got != want {
			t.Errorf("short(%q) = %q, want %q", in, got, want)
		}
	}
}
