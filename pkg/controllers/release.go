// The comments // --8<-- mark the section the docs include.

package controllers

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/strs"
)

// Reasons of a Cluster's Released condition.
const (
	// ReasonReleased: the controller has let go of the paused Cluster. It does not read its nodes,
	// and deleting its Machines does not remove their nodes.
	ReasonReleased = "Released"
	// ReasonReleasing: the controller is letting go of the Cluster, but some of its Machines still
	// have the remove finalizer.
	ReasonReleasing = "Releasing"
	// ReasonNotPaused: the Cluster has the release annotation but is not paused, so the annotation
	// has no effect.
	ReasonNotPaused = "NotPaused"
)

// --8<-- [start:released]

// releaseAsked reports whether the Cluster has the release annotation with the value "true".
func releaseAsked(c *v1.Cluster) bool { return c.Annotations[v1.AnnotationRelease] == "true" }

// released reports whether the Cluster is released: it is paused and has the release annotation.
// Requiring both means that a stray annotation cannot release a cluster that is in use.
func released(c *v1.Cluster) bool { return c.Spec.Paused && releaseAsked(c) }

// --8<-- [end:released]

// releaseStatus returns the Cluster's Released condition, or nil without the annotation. The
// bool tells the reconcile to stop there, because a released Cluster is not pinned, built, synced or
// run. holding lists the cluster's Machines that still have the remove finalizer.
func releaseStatus(c *v1.Cluster, holding []string) (*metav1.Condition, bool) {
	// --8<-- [start:status]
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
	// --8<-- [end:status]
}
