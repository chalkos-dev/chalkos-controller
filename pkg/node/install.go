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

// Reasons of an install that did not happen.
const (
	// ReasonUnreachable: the node does not answer.
	ReasonUnreachable = "Unreachable"
	// ReasonNormalMode: the node answered in normal mode, as after it rebooted into an install.
	ReasonNormalMode = "NormalMode"
	// ReasonFingerprintMismatch: the node presents another certificate than spec.fingerprint names.
	ReasonFingerprintMismatch = "FingerprintMismatch"
	// ReasonBootstrapRefused: the node's image, or the pool's, carries a Bootstrap CA that issued
	// none of the client certificates the controller presents.
	ReasonBootstrapRefused = "BootstrapRefused"
	// ReasonBootstrapClientInvalid: a Secret of the Cluster's spec.bootstrapClients is missing or
	// holds no certificate and key of one pair.
	ReasonBootstrapClientInvalid = "BootstrapClientInvalid"
	// ReasonBootstrapClientExpired: the certificate of a Secret of the Cluster's
	// spec.bootstrapClients expired.
	ReasonBootstrapClientExpired = "BootstrapClientExpired"
	// ReasonNameNotIssuable: the machine's name is retired, or its cutoff lies ahead.
	ReasonNameNotIssuable = "NameNotIssuable"
	// ReasonConfigFailed: the node's config does not build.
	ReasonConfigFailed = "ConfigFailed"
	// ReasonImageUnreadable: the pool's image cannot be read from its registry.
	ReasonImageUnreadable = "ImageUnreadable"
	// ReasonPlatformMismatch: the node runs an image of another platform than its pool's image.
	ReasonPlatformMismatch = "PlatformMismatch"
	// ReasonSecretsMissing: the pool's image declares materials the store lacks.
	ReasonSecretsMissing = "SecretsMissing"
	// ReasonConfigRefused: the pool's image refuses the node's config.
	ReasonConfigRefused = "ConfigRefused"
	// ReasonPasswordFallback: the node's storage falls back to a password, which the controller
	// cannot ask for.
	ReasonPasswordFallback = "PasswordFallback"
	// ReasonStoreChanged: the secrets store moved on while the install was prepared.
	ReasonStoreChanged = "StoreChanged"
	// ReasonInstallFailed: the node failed the install; running it again continues it.
	ReasonInstallFailed = "InstallFailed"
)

// Error is an install that did not happen. Its message carries no Secret value of the node's
// config. A Permanent one stands until the cluster's objects or the machine change; the others may
// pass when tried again.
type Error struct {
	Reason    string
	Permanent bool
	Message   string
}

func (e *Error) Error() string { return e.Message }

// bootstrapRemedy says where a bootstrap client goes, after an error that the node accepts
// installers of another Bootstrap CA.
const bootstrapRemedy = "; add a client of that Bootstrap CA, which chalkbuild bootstrap-ca client issues, to the Cluster's spec.bootstrapClients as a kubernetes.io/tls Secret"

// BootstrapClient is a client certificate of a Bootstrap CA, with its key, that the install
// presents to a node whose image carries that CA, and the Secret that holds it.
type BootstrapClient struct {
	Secret      string
	Certificate tls.Certificate
}

// ParseBootstrapClient parses the bootstrap client of the Secret's tls.crt and tls.key. A pair
// that does not parse or match is ReasonBootstrapClientInvalid, and a certificate that expired by
// now ReasonBootstrapClientExpired, both permanent until the Secret changes.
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

// InstallRequest is the install of a node that waits in maintenance mode.
type InstallRequest struct {
	// Address is where the node's chalkd answers, and Node the machine's name.
	Address, Node string
	// Cluster is the node's cluster, whose images and documents the install takes.
	Cluster *deliver.Cluster
	// Secrets are the cluster's secrets store's, and Certificate an admin certificate of their
	// cluster CA.
	Secrets     clustersecrets.Secrets
	Certificate *tls.Certificate
	// BootstrapClients are the cluster's bootstrap clients, which a node whose image carries a
	// Bootstrap CA gets ahead of Certificate: the first that CA issued.
	BootstrapClients []BootstrapClient
	// Presented, when set, hears which of BootstrapClients the node accepted, before the node
	// gets anything.
	Presented func(BootstrapClient)
	// Fingerprint, when set, is the only certificate fingerprint the node may present; empty
	// trusts the certificate it presents first.
	Fingerprint string
	// DialTimeout bounds reaching the node; zero leaves it to ctx.
	DialTimeout time.Duration
	// Pinned hears the fingerprint the install is pinned to before the node gets anything; its
	// error stops the install and is returned as it is.
	Pinned func(ctx context.Context, fingerprint string) error
	// Recheck refuses the install just before it is sent, as when the secrets store moved on.
	Recheck func(ctx context.Context) error
	// Sending hears that the install is sent next, once every check passed: from then on the
	// node may hold a certificate of its name. Its error stops the install and is returned as
	// it is.
	Sending func(ctx context.Context) error
	// Warn, when set, hears the warnings of the install's preflight.
	Warn func(warning string)
}

// Install installs the node from maintenance mode, as chalkctl install --insecure does, or as
// with --fingerprint when r.Fingerprint is set: it pins the connection to the certificate the
// node presents, checks the node's config against the pool's image and sends the install over
// that connection alone. A node that runs the installer installs the pool's image by digest onto
// the system disk its config names. One that runs an image installs in place: with that image
// when it is the pool's, without a pull, else with the pool's image by digest. A failure other
// than Pinned's or Sending's is an *Error.
//
// The node's answer that it waits in maintenance mode comes over a connection nobody verified:
// whoever answers at the address can give it. Install therefore sends nothing before Pinned has
// recorded the fingerprint of the certificate the connection is pinned to.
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
	// A preset fingerprint pins the first dial already, so a node that presents another
	// certificate never gets a call; without one the node is trusted on first use.
	want := pki.NormalizeFingerprint(r.Fingerprint)
	// The bootstrap clients first and the admin certificate last, as sdk.Trust picks among them.
	certs := make([]tls.Certificate, 0, len(r.BootstrapClients)+1)
	for _, b := range r.BootstrapClients {
		certs = append(certs, b.Certificate)
	}
	certs = append(certs, *r.Certificate)
	// presented is the index of the certificate presented last to a node that named the CAs it
	// accepts; -1 while none was.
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
	// The values to scrub come from the resolved config, before anything quotes them.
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
	// Install reads the image again, through the node's mirrors as fleet read it.
	if req.Sources, err = nc.RegistrySources(a.Reference); err != nil {
		return fail(ReasonImageUnreadable, false, err)
	}
	var ct sdk.Contract
	switch {
	case info.GetInstaller():
		ct, err = r.Cluster.ImageContract(r.Node)
	case a.Header.RootHash != "" && len(info.GetRootHash()) > 0 && hex.EncodeToString(info.GetRootHash()) == a.Header.RootHash:
		// The node runs the pool's image: it installs that image in place, which needs no pull.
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

// refused reports whether err refuses the node's config until the config or the image changes:
// the client's check of it, or the node's.
func refused(err error) bool {
	if ne, ok := errors.AsType[*flavor.NodeError](err); ok && ne.Refused {
		return true
	}
	return sdk.Refused(err)
}

// presentedFingerprint is the fingerprint of the certificate the node at addr presents, read by a
// connection pinned to want: one whose handshake fails at the fingerprint sends the node nothing.
// It is empty when the node presents none.
func presentedFingerprint(ctx context.Context, addr, want string, cert *tls.Certificate) string {
	conn, err := sdk.Dial(addr, sdk.Trust{Fingerprint: want}, cert)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_, _ = conn.Info(ctx, &nodev1.InfoRequest{})
	return conn.Fingerprint()
}

// Scrub replaces each value of the Secrets among docs that msg holds with <redacted>, as it is
// and as Go's %q and JSON escape it inside quotes, so an error that quotes a value carries it
// into no Machine's status and no event. Values that overlap or touch in msg become one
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
	// Every occurrence of every value, as a span [start, end) of msg.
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

// unquoted is s without its first and last byte, the quotes around a quoted string.
func unquoted(s string) string { return s[1 : len(s)-1] }
