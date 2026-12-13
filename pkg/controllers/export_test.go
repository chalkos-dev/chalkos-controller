package controllers

import (
	"context"
	"time"

	"github.com/go-logr/logr"
	"sigs.k8s.io/controller-runtime/pkg/client"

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

// RecoverApproval exposes the Recover of the disrupt Operation op of the Machine m to the envtest.
func RecoverApproval(ctx context.Context, c client.Client, op, m client.ObjectKey) (time.Time, error) {
	var o v1.Operation
	if err := c.Get(ctx, op, &o); err != nil {
		return time.Time{}, err
	}
	return (&machineDisruption{client: c, reader: c, op: op, opUID: o.UID, machine: m}).Recover(ctx)
}

// SetOperationStatus exposes setOperationStatus to the envtest.
func SetOperationStatus(ctx context.Context, c client.Client, op *v1.Operation, change func(*v1.Operation)) error {
	return setOperationStatus(ctx, c, op, change)
}

// HoldForRemoval exposes holdForRemoval to the envtest.
func HoldForRemoval(ctx context.Context, c client.Client, m *v1.Machine) error {
	return holdForRemoval(ctx, c, c, m)
}
