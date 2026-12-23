// The comments // --8<-- mark the section the docs include.

package node

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	"github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	"github.com/chalkos-dev/chalkos/pkg/storage"
)

// Reasons why an install did not happen.
const (
	// ReasonUnreachable: the node does not answer.
	ReasonUnreachable = "Unreachable"
	// ReasonNormalMode: the node answered in normal mode, for example because it rebooted into an
	// install.
	ReasonNormalMode = "NormalMode"
	// ReasonFingerprintMismatch: the node's certificate does not match spec.fingerprint.
	ReasonFingerprintMismatch = "FingerprintMismatch"
	// ReasonBootstrapRefused: the node's image or the pool's image has a Bootstrap CA, and that CA
	// issued none of the controller's client certificates.
	ReasonBootstrapRefused = "BootstrapRefused"
	// ReasonBootstrapClientInvalid: a Secret in the Cluster's spec.bootstrapClients is missing, or
	// does not have a matching certificate and key.
	ReasonBootstrapClientInvalid = "BootstrapClientInvalid"
	// ReasonBootstrapClientExpired: the certificate in a Secret of the Cluster's
	// spec.bootstrapClients has expired.
	ReasonBootstrapClientExpired = "BootstrapClientExpired"
	// ReasonNameNotIssuable: the machine's name is retired, or its cutoff is in the future.
	ReasonNameNotIssuable = "NameNotIssuable"
	// ReasonConfigFailed: the node's config cannot be built.
	ReasonConfigFailed = "ConfigFailed"
	// ReasonImageUnreadable: the pool's image cannot be read from its registry.
	ReasonImageUnreadable = "ImageUnreadable"
	// ReasonPlatformMismatch: the node runs an image for a different platform than its pool's
	// image.
	ReasonPlatformMismatch = "PlatformMismatch"
	// ReasonSecretsMissing: the pool's image declares materials that are missing from the secrets
	// store.
	ReasonSecretsMissing = "SecretsMissing"
	// ReasonConfigRefused: the pool's image refuses the node's config.
	ReasonConfigRefused = "ConfigRefused"
	// ReasonPasswordFallback: the node's storage falls back to a password, which the controller
	// cannot ask for.
	ReasonPasswordFallback = "PasswordFallback"
	// ReasonStoreChanged: the secrets store changed while the install was prepared.
	ReasonStoreChanged = "StoreChanged"
	// ReasonInstallFailed: the install failed on the node. Running it again continues it.
	ReasonInstallFailed = "InstallFailed"
)

// Error means that an install did not happen. Its message never contains a Secret value from the
// node's config. A Permanent error stays until the cluster's objects or the machine change. Other
// errors may go away on a retry.
type Error struct {
	Reason    string
	Permanent bool
	Message   string
}

func (e *Error) Error() string { return e.Message }

// bootstrapRemedy is added to the error for a node that only accepts clients of another Bootstrap
// CA. It says where to add such a client.
const bootstrapRemedy = "; add a client of that Bootstrap CA, which chalkbuild bootstrap-ca client issues, to the Cluster's spec.bootstrapClients as a kubernetes.io/tls Secret"

// BootstrapClient is a client certificate and key issued by a Bootstrap CA, and the Secret they
// come from. The install presents it to a node whose image has that CA.
type BootstrapClient struct {
	Secret      string
	Certificate tls.Certificate
}

// ParseBootstrapClient parses the bootstrap client in the Secret's tls.crt and tls.key. It returns
// ReasonBootstrapClientInvalid if they do not parse or match, and ReasonBootstrapClientExpired if
// the certificate has expired at now. Both are permanent until the Secret changes.
func ParseBootstrapClient(secret string, crt, key []byte, now time.Time) (BootstrapClient, error) {
	cert, err := tls.X509KeyPair(crt, key)
	if err != nil {
		return BootstrapClient{}, &Error{Reason: ReasonBootstrapClientInvalid, Permanent: true,
			Message: fmt.Sprintf("the Secret %s of spec.bootstrapClients holds no bootstrap client in tls.crt and tls.key: %v", secret, err)}
	}
	if !now.Before(cert.Leaf.NotAfter) {
		return BootstrapClient{}, &Error{Reason: ReasonBootstrapClientExpired, Permanent: true,
			Message: fmt.Sprintf("the bootstrap client %s of the Secret %s, of the Bootstrap CA %s, expired on %s; issue a new one with chalkbuild bootstrap-ca client and replace the Secret's tls.crt and tls.key",
				cert.Leaf.Subject.CommonName, secret, cert.Leaf.Issuer.CommonName, cert.Leaf.NotAfter.UTC().Format(time.DateOnly))}
	}
	return BootstrapClient{Secret: secret, Certificate: cert}, nil
}

// InstallRequest describes the install of a node that waits in maintenance mode.
type InstallRequest struct {
	// Address is where the node's chalkd answers. Node is the machine's name.
	Address, Node string
	// Cluster is the node's cluster. The install uses its images and documents.
	Cluster *deliver.Cluster
	// Secrets is the content of the cluster's secrets store. Certificate is an admin certificate
	// issued by its cluster CA.
	Secrets     clustersecrets.Secrets
	Certificate *tls.Certificate
	// BootstrapClients are the cluster's bootstrap clients. A node whose image has a Bootstrap CA
	// is shown the first one that CA issued, in preference to Certificate.
	BootstrapClients []BootstrapClient
	// Presented is optional. It is called with the bootstrap client the node accepted, before
	// anything is sent to the node.
	Presented func(BootstrapClient)
	// Fingerprint, if set, is the only certificate fingerprint the node may present. If it is
	// empty, the first certificate the node presents is trusted.
	Fingerprint string
	// DialTimeout limits how long reaching the node may take. Zero means only ctx limits it.
	DialTimeout time.Duration
	// Pinned is called with the pinned fingerprint before anything is sent to the node. If it
	// returns an error, the install stops and returns that error unchanged.
	Pinned func(ctx context.Context, fingerprint string) error
	// Recheck runs right before the install is sent and can still refuse it, for example because
	// the secrets store changed.
	Recheck func(ctx context.Context) error
	// Sending is called after every check has passed, right before the install is sent. From then
	// on the node may have a certificate for its name. If it returns an error, the install stops
	// and returns that error unchanged.
	Sending func(ctx context.Context) error
	// Warn is optional. It is called with each warning of the checks before the install.
	Warn func(warning string)
}

// Install installs a node that waits in maintenance mode. It pins the connection to the certificate
// the node presents, which must match r.Fingerprint if that is set, checks the node's config
// against the pool's image, and sends the install over the same connection.
//
// A node that runs the installer pulls the pool's image by digest and writes it to the system disk
// from its config. A node that runs an image installs in place. It pulls the pool's image only if
// it runs another one.
//
// Until Pinned has recorded the certificate's fingerprint, Install sends nothing: the node's claim
// to be in maintenance mode comes over an unverified connection, so anyone at that address could
// have made it. Errors other than those of Pinned and Sending are of type *Error.
func Install(ctx context.Context, r InstallRequest) error {
	var docs []config.Document
	fail := func(reason string, permanent bool, err error) error {
		return &Error{Reason: reason, Permanent: permanent, Message: Scrub(err.Error(), docs)}
	}
	now := time.Now()
	if err := sdk.IssuableName(r.Secrets, r.Node, now); err != nil {
		return fail(ReasonNameNotIssuable, true, err)
	}
	dctx, cancel := ctx, context.CancelFunc(func() {})
	if r.DialTimeout > 0 {
		dctx, cancel = context.WithTimeout(ctx, r.DialTimeout)
	}
	defer cancel()
	// A preset fingerprint already pins the first connection, so a node with a different
	// certificate never gets a call. Without one, the node is trusted on first use.
	want := pki.NormalizeFingerprint(r.Fingerprint)
	// --8<-- [start:offered]
	// sdk.Trust picks in this order: the bootstrap clients first, the admin certificate last.
	certs := make([]tls.Certificate, 0, len(r.BootstrapClients)+1)
	for _, b := range r.BootstrapClients {
		certs = append(certs, b.Certificate)
	}
	certs = append(certs, *r.Certificate)
	// --8<-- [end:offered]
	// presented is the index of the last certificate presented to a node that listed the CAs it
	// accepts, or -1 if there was none.
	var presented atomic.Int64
	presented.Store(-1)
	trust := sdk.Trust{Fingerprint: want, Insecure: want == "", ClientCertificates: certs,
		Presented: func(i int) { presented.Store(int64(i)) }}
	conn, info, fp, err := sdk.DialMaintenance(dctx, r.Address, trust)
	if want != "" && err != nil && !errors.Is(err, sdk.ErrInstalled) && !errors.Is(err, sdk.ErrBootstrapRefused) {
		if presented := presentedFingerprint(dctx, r.Address, want, r.Certificate); presented != "" && presented != want {
			return fail(ReasonFingerprintMismatch, true, fmt.Errorf("the node at %s presents a certificate of fingerprint %s, not %s as spec.fingerprint says; a node in maintenance mode makes a new certificate each time it boots, so read the fingerprint off its console again", r.Address, presented, want))
		}
	}
	cancel()
	switch {
	case errors.Is(err, sdk.ErrInstalled):
		return fail(ReasonNormalMode, false, fmt.Errorf("the node at %s answers in normal mode", r.Address))
	case errors.Is(err, sdk.ErrBootstrapRefused):
		return fail(ReasonBootstrapRefused, true, fmt.Errorf("the node at %s refuses the controller's client certificates: %w%s", r.Address, err, bootstrapRemedy))
	case err != nil:
		return fail(ReasonUnreachable, false, fmt.Errorf("reach %s at %s: %w", r.Node, r.Address, err))
	}
	defer conn.Close()
	if err := r.Pinned(ctx, fp); err != nil {
		return err
	}
	if i := int(presented.Load()); i >= 0 && i < len(r.BootstrapClients) && r.Presented != nil {
		r.Presented(r.BootstrapClients[i])
	}
	nc, err := r.Cluster.Config(r.Node)
	if err != nil {
		return fail(ReasonConfigFailed, true, err)
	}
	// Take the values to scrub from the resolved config, before anything quotes them.
	if dc, err := r.Cluster.DesiredConfig(r.Node); err == nil {
		docs = dc.Documents
	}
	a, err := nc.Artifact()
	if err != nil {
		return fail(ReasonImageUnreadable, false, fmt.Errorf("read the image %s: %w", nc.ImageOCI, err))
	}
	req := sdk.InstallRequest{
		Node: r.Node, Secrets: r.Secrets, ClientCertificates: certs,
		Flavors: r.Cluster.Flavors(), Now: now, Image: a.Reference, OntoDisk: info.GetInstaller(),
	}
	// Install reads the image again, so it needs the same mirrors that fleet used for the node.
	if req.Sources, err = nc.RegistrySources(a.Reference); err != nil {
		return fail(ReasonImageUnreadable, false, err)
	}
	var ct sdk.Contract
	switch {
	case info.GetInstaller():
		ct, err = r.Cluster.ImageContract(r.Node)
	case a.Header.RootHash != "" && len(info.GetRootHash()) > 0 && hex.EncodeToString(info.GetRootHash()) == a.Header.RootHash:
		// The node already runs the pool's image. It installs that image in place and pulls
		// nothing.
		req.Image = ""
		if ct, err = sdk.NodeContract(ctx, conn, r.Cluster.Flavors(), r.Node); err == nil {
			req.Declarations, err = deliver.NodeDeclarations(r.Cluster, r.Node, ct, "the pool's image")
		}
	default:
		if err = r.Cluster.SamePlatform(r.Node, info.GetPlatform()); err != nil {
			return fail(ReasonPlatformMismatch, true, err)
		}
		ct, err = r.Cluster.ImageContract(r.Node)
	}
	if err != nil {
		return fail(ReasonImageUnreadable, false, err)
	}
	warnings, err := deliver.CheckDeclared(r.Cluster, &r.Secrets, cmp.Or(req.Image, a.Reference), ct)
	if err != nil {
		return fail(ReasonSecretsMissing, false, err)
	}
	for _, w := range warnings {
		if r.Warn != nil {
			r.Warn(Scrub(w, docs))
		}
	}
	d, resolved, err := r.Cluster.Delivery(ctx, r.Node, ct)
	if resolved != nil {
		docs = resolved
	}
	if err != nil {
		if refused(err) {
			return fail(ReasonConfigRefused, true, err)
		}
		return fail(ReasonConfigFailed, false, err)
	}
	if d.Identity.Storage.Fallback == storage.FallbackPassword {
		return fail(ReasonPasswordFallback, true, fmt.Errorf("%s's storage falls back to a password when its TPM fails, which the controller cannot ask for; use the fallback recovery-key or none, or install the node with chalkctl install", r.Node))
	}
	if err := r.Recheck(ctx); err != nil {
		return fail(ReasonStoreChanged, false, err)
	}
	if err := r.Sending(ctx); err != nil {
		return err
	}
	req.Documents = docs
	err = sdk.Install(ctx, conn, req)
	switch {
	case err == nil, sdk.InstalledAndReboots(err):
		return nil
	case errors.Is(err, sdk.ErrBootstrapRefused):
		return fail(ReasonBootstrapRefused, true, fmt.Errorf("%w%s", err, bootstrapRemedy))
	case refused(err):
		return fail(ReasonConfigRefused, true, err)
	default:
		return fail(ReasonInstallFailed, false, err)
	}
}

// refused reports whether err means that the node's config was refused, by the check on the client
// or by the node. Trying again only helps once the config or the image changes.
func refused(err error) bool {
	if ne, ok := errors.AsType[*flavor.NodeError](err); ok && ne.Refused {
		return true
	}
	return sdk.Refused(err)
}

// presentedFingerprint returns the fingerprint of the certificate the node at addr presents, or ""
// if it presents none. The connection is pinned to want, so if the fingerprint does not match, the
// handshake fails and nothing is sent to the node.
func presentedFingerprint(ctx context.Context, addr, want string, cert *tls.Certificate) string {
	conn, err := sdk.Dial(addr, sdk.Trust{Fingerprint: want}, cert)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_, _ = conn.Info(ctx, &nodev1.InfoRequest{})
	return conn.Fingerprint()
}

// Scrub replaces every value of the Secrets in docs that appears in msg with <redacted>. It also
// finds values escaped by Go's %q or by JSON. This keeps Secret values quoted in an error out of
// the Machine's status and out of events. Values that overlap or touch in msg become one
// <redacted>, so no part of either is left.
func Scrub(msg string, docs []config.Document) string {
	var values []string
	for _, keys := range config.Documents(docs).Secrets() {
		for _, v := range keys {
			if v == "" {
				continue
			}
			values = append(values, v, unquoted(strconv.Quote(v)))
			if j, err := json.Marshal(v); err == nil {
				values = append(values, unquoted(string(j)))
			}
			var b strings.Builder
			e := json.NewEncoder(&b)
			e.SetEscapeHTML(false)
			if e.Encode(v) == nil {
				values = append(values, unquoted(strings.TrimSuffix(b.String(), "\n")))
			}
		}
	}
	// Collect every occurrence of every value as a span [start, end) of msg.
	var spans [][2]int
	for _, v := range values {
		for i := 0; ; {
			j := strings.Index(msg[i:], v)
			if j < 0 {
				break
			}
			spans = append(spans, [2]int{i + j, i + j + len(v)})
			i += j + 1
		}
	}
	slices.SortFunc(spans, func(a, b [2]int) int { return cmp.Compare(a[0], b[0]) })
	var out strings.Builder
	at := 0
	for i := 0; i < len(spans); {
		start, end := spans[i][0], spans[i][1]
		for i++; i < len(spans) && spans[i][0] <= end; i++ {
			end = max(end, spans[i][1])
		}
		out.WriteString(msg[at:start])
		out.WriteString("<redacted>")
		at = end
	}
	out.WriteString(msg[at:])
	return out.String()
}

// unquoted returns s without its first and last byte, which are the quotes.
func unquoted(s string) string { return s[1 : len(s)-1] }
