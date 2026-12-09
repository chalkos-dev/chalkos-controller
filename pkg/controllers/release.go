package controllers

import v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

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
