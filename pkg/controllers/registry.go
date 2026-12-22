package controllers

import (
	"context"
	"crypto/tls"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/ociimage"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"

	"github.com/chalkos-dev/chalkos-controller/pkg/node"
)

// registryReader returns the credentials the controller reads c's images with: the pod's docker
// config, and the cluster CAs and an admin certificate from c's store, for Registry documents with
// ca: cluster or clientCertificate: cluster. fleet calls it at the first read. If the store cannot
// be read, those registries fail and the next reconcile tries again.
func registryReader(ctx context.Context, r client.Reader, c *v1.Cluster) func() (ociimage.Reader, error) {
	return func() (ociimage.Reader, error) {
		rd := ociimage.Reader{Keychain: authn.DefaultKeychain}
		st, err := secretsourcekube.LoadStore(ctx, r, c)
		if err != nil {
			return rd, err
		}
		cas, err := pki.BundlePool(st.Secrets.CABundle())
		if err != nil {
			return rd, err
		}
		cert, err := sdk.AdminCertificate(st.Secrets, node.ClientName, time.Now())
		if err != nil {
			return rd, err
		}
		rd.ClusterCAs = cas
		rd.Certificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return cert, nil }
		return rd, nil
	}
}
