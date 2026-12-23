// Package node connects the controller to a cluster's nodes through the chalkos SDK. It does not
// use Kubernetes objects. The reconcilers write its results to the API.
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

// ClientName is the name in the controller's admin certificates. It appears in chalkd's logs.
const ClientName = "chalkos-controller"

// Observation is what an installed node reports.
type Observation struct {
	// RootHash is the root hash of the image the node runs. StagedRootHash is that of the image it
	// boots next, or empty.
	RootHash, StagedRootHash string
	// CertificateNotAfter is when the node's certificate expires.
	CertificateNotAfter time.Time
	// CertificateRenewAt is when the node's certificate becomes due for renewal.
	CertificateRenewAt time.Time
	// TrustGeneration is the generation of the node's trust.
	TrustGeneration uint64
	// Running and Staged are the versions of the node's running and staged config.
	Running, Staged string
	// Materials is true if the node has managed materials, because it joined its cluster or
	// bootstrapped it. A node installed after the bootstrap has none until it joins.
	Materials bool
}

// Observe reads the installed node called name at addr. It presents cert and verifies the node with
// the cluster CAs in s. Like sdk.DialInstalled, it returns sdk.ErrNotInstalled for a node in
// maintenance mode and sdk.ErrOtherNode for a node installed under another name.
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

// UnknownCertificate reports whether Observe failed because the cluster CAs did not issue the
// node's certificate. It returns that certificate if the error has it.
//
// The node may be in maintenance mode. If the error is also sdk.ErrNotInstalled, the node said so,
// but nothing verified that answer. A node whose image has a Bootstrap CA refuses the call that
// would say so. Otherwise the node belongs to another cluster, or the server is no node at all.
func UnknownCertificate(err error) (*x509.Certificate, bool) {
	e, ok := errors.AsType[x509.UnknownAuthorityError](err)
	if !ok {
		return nil, false
	}
	return e.Cert, true
}
