// Package node reaches a cluster's nodes for the controller through chalkos's SDK. It knows nothing
// of Kubernetes objects; the reconcilers write what it returns.
package node

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"time"

	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
)

// ClientName is the name the controller's admin certificates carry, which chalkd's logs show.
const ClientName = "chalkos-controller"

// Observation is what an installed node reports.
type Observation struct {
	// RootHash is the image the node runs; StagedRootHash the image it boots next, if any.
	RootHash, StagedRootHash string
	// CertificateNotAfter is when the node's certificate expires.
	CertificateNotAfter time.Time
	// CertificateRenewAt is from when the node's certificate is due for renewal.
	CertificateRenewAt time.Time
	// TrustGeneration is the generation of the trust the node holds.
	TrustGeneration uint64
	// Running and Staged are the versions of the config the node runs and has staged.
	Running, Staged string
	// Materials is set when the node holds managed materials: it joined its cluster, or the
	// bootstrap ran on it. A node installed after the bootstrap holds none until it joins.
	Materials bool
}

// Observe reads the installed node name at addr, verified by the cluster CAs of s, the cluster's
// secrets, presenting cert, as sdk.DialInstalled does: a node in maintenance mode fails with
// sdk.ErrNotInstalled, one installed under another name with sdk.ErrOtherNode.
func Observe(ctx context.Context, addr string, s clustersecrets.Secrets, name string, cert *tls.Certificate) (Observation, error) {
	conn, info, err := sdk.DialInstalled(ctx, addr, s, name, cert)
	if err != nil {
		return Observation{}, err
	}
	defer conn.Close()
	st, err := conn.Status(ctx, &nodev1.StatusRequest{})
	if err != nil {
		return Observation{}, err
	}
	o := Observation{
		RootHash:        hex.EncodeToString(info.GetRootHash()),
		TrustGeneration: st.GetTrustState().GetGeneration(),
		Running:         st.GetConfigVersion(),
		Staged:          st.GetStagedConfigVersion(),
		Materials:       st.GetMaterials() != nil,
	}
	if staged := st.GetBoot().GetStaged().GetRootHash(); len(staged) > 0 {
		o.StagedRootHash = hex.EncodeToString(staged)
	}
	if peer := conn.PeerCertificates(); len(peer) > 0 {
		o.CertificateNotAfter, o.CertificateRenewAt = peer[0].NotAfter, pki.RenewAt(peer[0])
	}
	return o, nil
}

// UnknownCertificate reports whether Observe's error is a node that presents a certificate the
// cluster CAs did not issue, without saying it waits in maintenance mode: a node in maintenance
// mode whose image carries a Bootstrap CA refuses the call that would say so, and so does a node
// of another cluster. It returns that certificate, when the error holds it.
func UnknownCertificate(err error) (*x509.Certificate, bool) {
	e, ok := errors.AsType[x509.UnknownAuthorityError](err)
	if !ok || errors.Is(err, sdk.ErrNotInstalled) {
		return nil, false
	}
	return e.Cert, true
}
