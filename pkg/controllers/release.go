package controllers

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// Reasons of a Cluster's Released condition.
const (
	// ReasonReleased: the controller let go of the paused Cluster: it reads no node of it, and
	// deleting its Machines removes no node.
	ReasonReleased = "Released"
	// ReasonReleasing: the controller lets go of the Cluster, and some of its Machines still hold
	// the remove finalizer.
	ReasonReleasing = "Releasing"
	// ReasonNotPaused: the release annotation is on a Cluster that is not paused; the controller
	// runs the cluster as before.
	ReasonNotPaused = "NotPaused"
)

// releaseAsked reports whether the Cluster carries the release annotation, set to "true".
func releaseAsked(c *v1.Cluster) bool { return c.Annotations[v1.AnnotationRelease] == "true" }

// released reports whether the controller lets go of the Cluster: it is paused and asks for it.
// The annotation on a Cluster that is not paused does nothing, so a stray annotation cannot let
// go of a running cluster.
func released(c *v1.Cluster) bool { return c.Spec.Paused && releaseAsked(c) }

// releaseStatus is the Cluster's Released condition, nil without the annotation, and whether the
// reconcile stops there: a released Cluster is neither pinned nor built, its store is not synced
// and no run is decided. holding are the Machines of the cluster that still hold the remove
// finalizer.
func releaseStatus(c *v1.Cluster, holding []string) (*metav1.Condition, bool) {
	switch {
	case !releaseAsked(c):
		return nil, false
	case !c.Spec.Paused:
		return &metav1.Condition{Type: v1.ConditionReleased, Status: metav1.ConditionFalse, Reason: ReasonNotPaused,
			Message: "the release annotation is set, but the cluster is not paused; pause it to release it"}, false
	case len(holding) > 0:
		return &metav1.Condition{Type: v1.ConditionReleased, Status: metav1.ConditionFalse, Reason: ReasonReleasing,
			Message: "the remove finalizer still holds the Machines " + strs.And(holding)}, true
	}
	return &metav1.Condition{Type: v1.ConditionReleased, Status: metav1.ConditionTrue, Reason: ReasonReleased,
		Message: "the controller reads no node of the cluster, and deleting its Machines removes no node"}, true
}
