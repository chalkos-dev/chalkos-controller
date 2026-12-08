package controllers

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// Reasons of the UpToDate condition that compare the image and config a node runs with its
// desired ones.
const (
	// ReasonUpToDate: the node runs its desired config.
	ReasonUpToDate = "UpToDate"
	// ReasonConfigDrift: the node runs another config than its desired one.
	ReasonConfigDrift = "ConfigDrift"
	// ReasonImageDrift: the node runs another image than its pool's.
	ReasonImageDrift = "ImageDrift"
)

// compared are the reasons upToDate gives. The Cluster reconciler's other reasons say why the
// desired version is unknown, and only it replaces them.
var compared = []string{ReasonNotObserved, ReasonUpToDate, ReasonConfigDrift, ReasonImageDrift}

// upToDate is the UpToDate condition of a Machine whose desired version is known: whether its
// node runs its pool's image, once known, and that version, unknown until the controller has read
// what the node runs.
func upToDate(m *v1.Machine) metav1.Condition {
	c := metav1.Condition{Type: v1.ConditionUpToDate, ObservedGeneration: m.Generation}
	v := m.Status.Config
	switch {
	case v == nil || v.Running == "":
		c.Status, c.Reason, c.Message = metav1.ConditionUnknown, ReasonNotObserved, "the controller has not read the config the node runs"
	case !reached(m):
		c.Status, c.Reason = metav1.ConditionUnknown, ReasonNotObserved
		c.Message = fmt.Sprintf("the controller does not reach the node; it last read the config %s", short(v.Running))
	case imageDrift(m):
		c.Status, c.Reason = metav1.ConditionFalse, ReasonImageDrift
		c.Message = fmt.Sprintf("the node runs the image %s, not its pool's %s", short(m.Status.OS.RootHash), short(m.Status.OS.DesiredRootHash))
	case v.Running == v.Desired:
		c.Status, c.Reason, c.Message = metav1.ConditionTrue, ReasonUpToDate, "the node runs its desired config"
	default:
		c.Status, c.Reason = metav1.ConditionFalse, ReasonConfigDrift
		c.Message = fmt.Sprintf("the node runs the config %s, not the desired %s", short(v.Running), short(v.Desired))
	}
	return c
}

// imageDrift reports whether m's node runs another image than its pool's, both known.
func imageDrift(m *v1.Machine) bool {
	o := m.Status.OS
	return o != nil && o.RootHash != "" && o.DesiredRootHash != "" && o.RootHash != o.DesiredRootHash
}

// desiredKnown reports whether the Cluster reconciler computed m's desired version and left
// UpToDate to the comparison.
func desiredKnown(m *v1.Machine) bool {
	c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionUpToDate)
	return m.Status.Config != nil && m.Status.Config.Desired != "" && c != nil && slices.Contains(compared, c.Reason)
}

// reached reports whether the controller's last read of m's node succeeded, so its running
// config is current.
func reached(m *v1.Machine) bool {
	c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionReady)
	return c != nil && (c.Reason == ReasonReachable || c.Reason == ReasonSecretsBehind)
}

// short is a version, a root hash or a digest cut to its first 12 hex characters, after a
// digest's algorithm, for messages.
func short(v string) string {
	hex := v[strings.Index(v, ":")+1:]
	if len(hex) > 12 {
		return v[:len(v)-len(hex)+12] + "…"
	}
	return v
}
