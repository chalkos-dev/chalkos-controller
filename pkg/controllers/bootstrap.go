package controllers

import (
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/node"
)

// bootstrapClients reads the bootstrap clients of the Secrets that c's spec.bootstrapClients
// names, in order, from c's namespace; the entries that name files are chalkctl's. A Secret that
// is missing, holds no key pair or holds a certificate that expired is a permanent *node.Error;
// another error is the API server's.
func bootstrapClients(ctx context.Context, r client.Reader, c *v1.Cluster, now time.Time) ([]node.BootstrapClient, error) {
	var out []node.BootstrapClient
	for _, b := range c.Spec.BootstrapClients {
		if b.SecretRef == nil {
			continue
		}
		name := b.SecretRef.Name
		var s corev1.Secret
		switch err := r.Get(ctx, client.ObjectKey{Namespace: c.Namespace, Name: name}, &s); {
		case apierrors.IsNotFound(err):
			return nil, &node.Error{Reason: node.ReasonBootstrapClientInvalid, Permanent: true,
				Message: fmt.Sprintf("the Secret %s that spec.bootstrapClients names does not exist; create it with kubectl create secret tls", name)}
		case err != nil:
			return nil, err
		}
		bc, err := node.ParseBootstrapClient(name, s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey], now)
		if err != nil {
			return nil, err
		}
		out = append(out, bc)
	}
	return out, nil
}

// waitsOnBootstrapClients are the reasons of an install that waits on a bootstrap client.
var waitsOnBootstrapClients = []string{node.ReasonBootstrapRefused, node.ReasonBootstrapClientInvalid, node.ReasonBootstrapClientExpired}

// waitingOnBootstrapClients maps a Secret to the Machines whose install waits on a bootstrap
// client, of the Clusters whose spec.bootstrapClients name the Secret.
func (r *MachineReconciler) waitingOnBootstrapClients(ctx context.Context, secret client.Object) []reconcile.Request {
	var clusters v1.ClusterList
	if err := r.Client.List(ctx, &clusters, client.InNamespace(secret.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list the Clusters of a namespace")
		return nil
	}
	naming := map[string]bool{}
	for _, c := range clusters.Items {
		if slices.ContainsFunc(c.Spec.BootstrapClients, func(b v1.BootstrapClient) bool {
			return b.SecretRef != nil && b.SecretRef.Name == secret.GetName()
		}) {
			naming[c.Name] = true
		}
	}
	if len(naming) == 0 {
		return nil
	}
	var machines v1.MachineList
	if err := r.Client.List(ctx, &machines, client.InNamespace(secret.GetNamespace())); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list the Machines of a namespace")
		return nil
	}
	var out []reconcile.Request
	for _, m := range machines.Items {
		c := meta.FindStatusCondition(m.Status.Conditions, v1.ConditionInstalled)
		if naming[m.Spec.ClusterRef.Name] && c != nil && slices.Contains(waitsOnBootstrapClients, c.Reason) {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&m)})
		}
	}
	return out
}
