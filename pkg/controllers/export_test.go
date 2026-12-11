package controllers

import (
	"context"

	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
)

// Missing exposes missing to the envtest.
func (r *ProvisionClassReconciler) Missing(ctx context.Context, c provision.Checked) ([]string, error) {
	return r.missing(ctx, c)
}
