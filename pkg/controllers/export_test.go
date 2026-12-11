package controllers

import (
	"context"

	"github.com/go-logr/logr"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
)

// Missing exposes missing to the envtest.
func (r *ProvisionClassReconciler) Missing(ctx context.Context, c provision.Checked) ([]string, error) {
	return r.missing(ctx, c)
}

// Joined exposes the OnJoined callback of a job's environment to the envtest.
func (x *Runner) Joined(c *v1.Cluster) func(ctx context.Context, node string) {
	return x.joined(c, logr.Discard())
}
