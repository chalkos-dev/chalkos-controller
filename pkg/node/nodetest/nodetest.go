// Package nodetest serves in-process chalkd nodes for the controller's tests: an installed node of
// a cluster's secrets, a node in maintenance mode that records the installs it is sent, and an
// image in an in-process registry. The nodes' and the image's schemas are chalkos's test fixtures,
// which its schematest embeds.
package nodetest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"sigs.k8s.io/yaml"

	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/api/node/v1/nodev1connect"
	"github.com/chalkos-dev/chalkos/pkg/chalkd"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/config/slot"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/nodeconfig"
	"github.com/chalkos-dev/chalkos/pkg/ociimage"
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"
	"github.com/chalkos-dev/chalkos/pkg/outputs"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/schema/schematest"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
	"github.com/chalkos-dev/chalkos/pkg/sdk/sdktest"
	"github.com/chalkos-dev/chalkos/pkg/sdk/simnode"
	"github.com/chalkos-dev/chalkos/pkg/tool/tooltest"
	"github.com/chalkos-dev/chalkos/pkg/uki/ukitest"
)

// RootHash is the root hash a test node runs.
var RootHash = strings.Repeat("ab", 32)

// Secrets is a new secrets file of the cluster, unflavored.
func Secrets(t testing.TB, cluster string) clustersecrets.Secrets {
	t.Helper()
	s, err := clustersecrets.Generate(cluster, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Installed serves the installed node name of the cluster of secrets, which runs RootHash and no
// config.
func Installed(t testing.TB, secrets clustersecrets.Secrets, name string) sdktest.Node {
	t.Helper()
	return Running(t, secrets, name, "")
}

// Running is Installed with the config of the version running, as Status reports it; "" runs
// none.
func Running(t testing.TB, secrets clustersecrets.Secrets, name, version string) sdktest.Node {
	t.Helper()
	return running(t, secrets, name, version, nil, nil)
}

// Delivered is Running with the identity and the storage section STATE records of the documents on
// the image of tag, as a node installed with them holds it: a delivery of documents of the same
// SystemDisk changes no disk, and a rotation reissues the node's certificate for its identity and
// changes the cluster CAs it verifies clients by.
func Delivered(t testing.TB, secrets clustersecrets.Secrets, name, version, tag, documents string) sdktest.Node {
	t.Helper()
	return delivered(t, secrets, name, version, tag, documents, false)
}

// Booted is Delivered with the UKI it booted on its ESP: a blessed entry of the image test-metal
// that boots RootHash. Its status then knows its boot, which a disruption waits for.
func Booted(t testing.TB, secrets clustersecrets.Secrets, name, version, tag, documents string) sdktest.Node {
	t.Helper()
	return delivered(t, secrets, name, version, tag, documents, true)
}

func delivered(t testing.TB, secrets clustersecrets.Secrets, name, version, tag, documents string, booted bool) sdktest.Node {
	t.Helper()
	docs, err := config.Parse(strings.NewReader(documents))
	if err != nil {
		t.Fatal(err)
	}
	a, err := ociimage.Read(t.Context(), tag, nil)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := sdk.ArtifactContract(nil, a)
	if err != nil {
		t.Fatal(err)
	}
	d, err := sdk.Check(t.Context(), ct, name, docs)
	if err != nil {
		t.Fatal(err)
	}
	section, err := json.Marshal(d.Identity.Storage)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := json.Marshal(d.Identity)
	if err != nil {
		t.Fatal(err)
	}
	return running(t, secrets, name, version, identity, func(s *chalkd.Server) {
		writeFile(t, filepath.Join(s.Paths.StateDir, "storage", "storage.json"), string(section))
		// The node applies a config: it renders its outputs in place and keeps its hostname.
		s.Loader.Render.Run = outputs.Direct{}
		s.Loader.SetHostname = func(string) error { return nil }
		// As chalkd, it verifies clients by the cluster CAs it trusts now, which a rotation of
		// the cluster CA changes.
		s.ClientCAs = func() *x509.CertPool { return s.Certificate.ClientCAs() }
		if booted {
			writeFile(t, filepath.Join(s.Paths.ESP, "EFI", "Linux", "chalkos_1.efi"), string(ukitest.UKI(
				map[string]string{"IMAGE_ID": "chalkos", "IMAGE_VERSION": "", "CHALKOS_IMAGE": "test-metal", "CHALKOS_PLATFORM": "metal"},
				"init=/x usrhash="+RootHash)))
		}
	})
}

// running is Running, whose slot records identity, {} when nil, with setup changing the server
// before it serves.
func running(t testing.TB, secrets clustersecrets.Secrets, name, version string, identity []byte, setup func(*chalkd.Server)) sdktest.Node {
	t.Helper()
	root := t.TempDir()
	s := &chalkd.Server{
		Mode:       nodev1.Mode_MODE_NORMAL,
		Paths:      chalkd.PathsUnder(root),
		Run:        &tooltest.Runner{},
		RebootNode: sdktest.StayUp,
	}
	s.Loader = nodeconfig.LoaderUnder(root)
	// The image test-metal, booting RootHash.
	writeFile(t, s.Paths.OSRelease, "IMAGE_ID=chalkos\nIMAGE_VERSION=\"\"\nCHALKOS_IMAGE=test-metal\nCHALKOS_PLATFORM=metal\n")
	writeFile(t, s.Paths.Cmdline, "init=/x usrhash="+RootHash+"\n")
	if setup != nil {
		setup(s)
	}
	n := sdktest.Serve(t, s, secrets.CA.Current.CertKey(), secrets.NodeIssuer.Current.CertKey(), name, nil)
	if version != "" {
		dir, err := s.Loader.Slot()
		if err != nil {
			t.Fatal(err)
		}
		if identity == nil {
			identity = []byte("{}")
		}
		if err := slot.Write(dir, slot.Stored{Version: version, Identity: identity}); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

// writeFile writes content to the file at path, creating its directory.
func writeFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Silent listens on an address that accepts connections and never answers, as a node that hangs
// does, until the test ends, and returns the address.
func Silent(t testing.TB) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	})
	return ln.Addr().String()
}

// Installs are the install headers a node of Maintenance received, and how it answers.
type Installs struct {
	mu      sync.Mutex
	headers []*nodev1.InstallHeader
	answer  error
	// infos counts the Info calls; past normalAfter, when that is set, the node answers them in
	// normal mode.
	infos, normalAfter int
}

// AnswerWith has the node answer each install it receives from now on with err; nil answers it
// as installed.
func (i *Installs) AnswerWith(err error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.answer = err
}

// NormalModeAfter has the node answer every Info call after the next n in normal mode, as a node
// that rebooted into an install meanwhile.
func (i *Installs) NormalModeAfter(n int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.normalAfter = i.infos + n
}

// Infos is how many Info calls the node received.
func (i *Installs) Infos() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.infos
}

// normalMode counts an Info call and reports whether the node answers it in normal mode.
func (i *Installs) normalMode() bool {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.infos++
	return i.normalAfter > 0 && i.infos > i.normalAfter
}

// Headers are the headers received so far, in order.
func (i *Installs) Headers() []*nodev1.InstallHeader {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]*nodev1.InstallHeader(nil), i.headers...)
}

// installHandler answers Install as Installs says, and keeps the header it received; and Info in
// normal mode.
type installHandler struct {
	nodev1connect.UnimplementedNodeServiceHandler
	got *Installs
}

func (h installHandler) Install(_ context.Context, stream nodev1connect.NodeServiceInstallServerStream) (*nodev1.InstallResponse, error) {
	msg, err := stream.Receive()
	if err != nil {
		return nil, err
	}
	h.got.mu.Lock()
	defer h.got.mu.Unlock()
	h.got.headers = append(h.got.headers, msg.GetHeader())
	if h.got.answer != nil {
		return nil, h.got.answer
	}
	return &nodev1.InstallResponse{}, nil
}

func (installHandler) Info(context.Context, *nodev1.InfoRequest) (*nodev1.InfoResponse, error) {
	return &nodev1.InfoResponse{Mode: nodev1.Mode_MODE_NORMAL}, nil
}

// Maintenance serves a node in maintenance mode whose image carries the cluster CA of secrets as
// its Bootstrap CA: it accepts no client without a certificate of that CA. It runs the image of
// RootHash, answers every install as installed and keeps answering in maintenance mode; Installs
// has the headers it received.
func Maintenance(t testing.TB, secrets clustersecrets.Secrets) (sdktest.Node, *Installs) {
	t.Helper()
	return serveMaintenance(t, secrets.CA.Current.CertKey(), sdktest.Maintenance())
}

// Bootstrap is Maintenance of a node whose image carries ca as its Bootstrap CA: it accepts no
// client without a certificate of ca.
func Bootstrap(t testing.TB, ca pki.CertKey) (sdktest.Node, *Installs) {
	t.Helper()
	return serveMaintenance(t, ca, sdktest.Maintenance())
}

// BootstrapCA is a new Bootstrap CA of the name.
func BootstrapCA(t testing.TB, name string) pki.CertKey {
	t.Helper()
	ca, err := pki.NewCA(name, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// BootstrapClient is a bootstrap client of ca, of the name, issued at issued for an hour, as
// chalkbuild bootstrap-ca client issues it.
func BootstrapClient(t testing.TB, ca pki.CertKey, name string, issued time.Time) pki.CertKey {
	t.Helper()
	ck, err := pki.IssueClient(ca, name, pki.RoleAdmin, time.Hour, issued)
	if err != nil {
		t.Fatal(err)
	}
	return ck
}

// Installer is Maintenance of a node that runs the installer, which installs onto a disk.
func Installer(t testing.TB, secrets clustersecrets.Secrets) (sdktest.Node, *Installs) {
	t.Helper()
	s := sdktest.Maintenance()
	s.Installer = true
	return serveMaintenance(t, secrets.CA.Current.CertKey(), s)
}

// serveMaintenance serves s in maintenance mode, accepting clients of ca alone.
func serveMaintenance(t testing.TB, ca pki.CertKey, s *chalkd.Server) (sdktest.Node, *Installs) {
	t.Helper()
	installs := &Installs{}
	node := sdktest.Serve(t, s, ca, pki.CertKey{}, "", func(h http.Handler) http.Handler {
		server := connect.NewServer()
		nodev1connect.RegisterNodeServiceHandler(server, installHandler{got: installs})
		in := http.NewServeMux()
		connecthttp.Mount(in, server)
		mux := http.NewServeMux()
		mux.Handle(nodev1connect.NodeServiceInstallProcedure, in)
		mux.HandleFunc(nodev1connect.NodeServiceInfoProcedure, func(w http.ResponseWriter, r *http.Request) {
			if installs.normalMode() {
				in.ServeHTTP(w, r)
			} else {
				h.ServeHTTP(w, r)
			}
		})
		mux.Handle("/", h)
		return mux
	})
	return node, installs
}

// Reboot has n serve a new self-signed certificate, as a node that boots again in maintenance
// mode does, and returns its fingerprint.
func Reboot(t testing.TB, n sdktest.Node) string {
	t.Helper()
	ck, err := pki.SelfSigned("chalkd", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair([]byte(ck.Certificate), []byte(ck.Key))
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	n.Served.Store(&pair)
	return pki.Fingerprint(leaf.Raw)
}

// SystemDisk and Network are documents of a node that the schemas of Image take.
const (
	SystemDisk = "apiVersion: storage.chalkos.dev/v1alpha1\nkind: SystemDisk\nmetadata: {name: system}\nspec: {disk: {serial: chalk-target}}\n"
	Network    = "apiVersion: networkd.chalkos.dev/v1alpha1\nkind: Network\nmetadata: {name: 10-uplink}\nspec: {network: {address: [10.0.0.21/24]}}\n"
)

// Documents are the documents of a MachineConfig from the YAML text of documents separated by
// "---" lines. It panics on text that is no YAML of documents, which only a test writes.
func Documents(text string) []v1.ConfigDocument {
	var docs []v1.ConfigDocument
	for _, part := range strings.Split("\n"+text, "\n---\n") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		raw, err := yaml.YAMLToJSON([]byte(part))
		if err != nil {
			panic(err)
		}
		var d v1.ConfigDocument
		if err := json.Unmarshal(raw, &d); err != nil {
			panic(err)
		}
		docs = append(docs, d)
	}
	return docs
}

// InsecureRegistry is a Registry document that lets the controller and the node read ref's
// registry, one Image serves in-process, over plain HTTP.
func InsecureRegistry(ref string) string {
	host, _, _ := strings.Cut(ref, "/")
	return "apiVersion: oci.chalkos.dev/v1alpha1\nkind: Registry\nmetadata: {name: test}\nspec: {host: \"" + host + "\", insecure: true}\n"
}

// Image pushes the unflavored image test-metal for metal of the root hash, whose schemas take
// SystemDisk and Network, to a registry served in-process, and returns its reference by tag and
// by digest. The schemas are chalkos's test fixtures.
func Image(t testing.TB, rootHash string) (tag, digest string) {
	t.Helper()
	tag = ocitest.Registry(t) + "/lab/test-metal:v1"
	return tag, Push(t, tag, rootHash)
}

// Push pushes the image of Image of the root hash to ref, as a tag that moves, and returns its
// reference by digest.
func Push(t testing.TB, ref, rootHash string) string {
	t.Helper()
	md := `{"schemaVersion": 0, "id": "chalkos", "name": "test-metal", "platform": "metal", "rootHash": "` + rootHash + `", "kinds": []}`
	img := ocitest.Image(t, ociimage.Header{ImageID: "chalkos", RootHash: rootHash, Architecture: "x86-64", Platform: "metal", Tag: "v1"},
		ociimage.Contract{Metadata: []byte(md), Schemas: schematest.Files(t, sdktest.Schemas...),
			Definitions: map[string][]byte{"50-state.conf": []byte("[Partition]\nLabel=state\n")}})
	return ocitest.Push(t, img, ref)
}

// fixtureDescriptor is the descriptor of the flavor fixture of FlavoredImage: the operation
// credential issues a client certificate from fixtureCA, derives from it, and calls no hook.
const fixtureDescriptor = `{"apiVersion": "orchestration.chalkos.dev/v1alpha1", "flavor": "fixture", "commands": {"names": ["fixture"]},
  "operations": {"credential": {"help": "Issue a credential", "derivesFrom": ["fixtureCA"], "steps": [
    {"name": "credential", "engine": "issue", "issue": {"from": "fixtureCA", "usages": ["client"], "subject": {"commonName": "'alice'"}, "validity": "'720h'"},
     "output": {"name": "credential", "type": "credential", "file": {"default": "credential.pem"}}}]}}}`

// FixtureDeclarations are the materials of FlavoredImage: one x509-ca, fixtureCA, which no node
// holds.
func FixtureDeclarations() *materials.Declarations {
	return &materials.Declarations{APIVersion: materials.APIVersion, Flavor: "fixture", Materials: map[string]materials.Material{
		"fixtureCA": {Type: materials.X509CA, Subject: &materials.Subject{CommonName: "fixture"}, Algorithm: "ecdsa-p256", Lifetime: "1y"},
	}}
}

// FlavoredImage pushes Image's image of the root hash with the flavor fixture: its descriptor, a
// hook table without hooks, and FixtureDeclarations. It returns its references by tag and by
// digest.
func FlavoredImage(t testing.TB, rootHash string) (tag, digest string) {
	t.Helper()
	declarations, err := json.Marshal(FixtureDeclarations())
	if err != nil {
		t.Fatal(err)
	}
	tag = ocitest.Registry(t) + "/lab/test-metal:v1"
	md := `{"schemaVersion": 0, "id": "chalkos", "name": "test-metal", "platform": "metal", "rootHash": "` + rootHash + `", "kinds": []}`
	img := ocitest.Image(t, ociimage.Header{ImageID: "chalkos", RootHash: rootHash, Architecture: "x86-64", Platform: "metal", Tag: "v1"},
		ociimage.Contract{Metadata: []byte(md), Schemas: schematest.Files(t, sdktest.Schemas...),
			Definitions:   map[string][]byte{"50-state.conf": []byte("[Partition]\nLabel=state\n")},
			Orchestration: []byte(fixtureDescriptor), Hooks: simnode.Table(t, "fixture"), Secrets: declarations})
	return tag, ocitest.Push(t, img, tag)
}
