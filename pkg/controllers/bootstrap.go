// The comments // --8<-- mark the section the docs include.

package controllers

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/node"
)

// --8<-- [start:read]

// bootstrapClients reads the bootstrap clients from the Secrets listed in c's
// spec.bootstrapClients, in order. It skips entries that refer to files, which only chalkctl uses
// and the API server refuses. A Secret that is missing, has no key pair or has an expired
// certificate is a permanent *node.Error. Other errors come from the API server.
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

// --8<-- [end:read]
