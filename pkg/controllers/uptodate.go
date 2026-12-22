package controllers

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// Reasons of the UpToDate condition from comparing a node's image and config with the desired ones.
const (
	// ReasonUpToDate: the node runs its desired config.
	ReasonUpToDate = "UpToDate"
	// ReasonConfigDrift: the node does not run its desired config.
	ReasonConfigDrift = "ConfigDrift"
	// ReasonImageDrift: the node does not run its pool's image.
	ReasonImageDrift = "ImageDrift"
)

// compared lists the reasons that upToDate can return. All other reasons come from the Cluster
// reconciler and explain why the desired version is unknown. Only the Cluster reconciler may
// replace those.
var compared = []string{ReasonNotObserved, ReasonUpToDate, ReasonConfigDrift, ReasonImageDrift}

// upToDate returns the UpToDate condition of a Machine whose desired version is known. It is True
// if the node runs that version, and also the pool's image if that is known. It is Unknown if the
// controller has not read what the node runs or does not reach the node.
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

// imageDrift reports whether m's node runs another image than its pool's. It is false if either is
// unknown.
func imageDrift(m *v1.Machine) bool {
	o := m.Status.OS
	return o != nil && o.RootHash != "" && o.DesiredRootHash != "" && o.RootHash != o.DesiredRootHash
}

// desiredKnown reports whether the Cluster reconciler has computed m's desired version, so that
// upToDate can compare it.
func desiredKnown(m *v1.Machine) bool {
	c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionUpToDate)
	return m.Status.Config != nil && m.Status.Config.Desired != "" && c != nil && slices.Contains(compared, c.Reason)
}

// reached reports whether the last read of m's node succeeded, which means that its running config
// is current.
func reached(m *v1.Machine) bool {
	c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionReady)
	return c != nil && (c.Reason == ReasonReachable || c.Reason == ReasonSecretsBehind)
}

// short shortens a version, root hash or digest to its first 12 hex characters for messages. It
// keeps the algorithm of a digest.
func short(v string) string {
	hex := v[strings.Index(v, ":")+1:]
	if len(hex) > 12 {
		return v[:len(v)-len(hex)+12] + "…"
	}
	return v
}
