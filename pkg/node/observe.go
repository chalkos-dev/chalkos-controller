// Package node reaches a fleet's nodes for the controller through chalkos's SDK. It knows nothing
// of Kubernetes objects; the reconcilers write what it returns.
package node

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"time"

	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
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
	// TrustGeneration is the generation of the trust the node holds.
	TrustGeneration uint64
	// Running and Staged are the versions of the config the node runs and has staged.
	Running, Staged string
}

// Observe reads the installed node name of the cluster at addr, verified by the OS CAs and the
// cluster's node CA of s, presenting cert, as sdk.DialInstalled does: a node in maintenance mode
// fails with sdk.ErrNotInstalled, one installed under another name with sdk.ErrOtherNode.
func Observe(ctx context.Context, addr string, s clustersecrets.Secrets, cluster, name string, cert *tls.Certificate) (Observation, error) {
	conn, info, err := sdk.DialInstalled(ctx, addr, s, cluster, name, cert)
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
	}
	if staged := st.GetBoot().GetStaged().GetRootHash(); len(staged) > 0 {
		o.StagedRootHash = hex.EncodeToString(staged)
	}
	if peer := conn.PeerCertificates(); len(peer) > 0 {
		o.CertificateNotAfter = peer[0].NotAfter
	}
	return o, nil
}
