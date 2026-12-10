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

// registryReader is who the controller reads c's images as: the default keychain, which reads the
// pod's docker config, and the cluster CAs and an admin certificate of c's store, for the Registry
// fields ca: cluster and clientCertificate: cluster. fleet calls it once, at the first read. A
// store it cannot read leaves the keychain alone, so the ca: cluster sources fail and the next
// reconcile reads again.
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
