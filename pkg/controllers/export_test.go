package controllers

import (
	"context"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// WaitingOnBootstrapClients maps a Secret to the Machines whose install waits on it, as the
// Machine reconciler's watch of Secrets does.
func WaitingOnBootstrapClients(ctx context.Context, c client.Client, secret client.Object) []reconcile.Request {
	return (&MachineReconciler{Client: c}).waitingOnBootstrapClients(ctx, secret)
}
