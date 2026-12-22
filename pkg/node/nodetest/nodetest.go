// Package nodetest runs chalkd nodes inside the test process for the controller's tests. It has
// installed nodes, nodes in maintenance mode that record the installs they get, and images in an
// in-process registry. The schemas are chalkos's test fixtures from schematest.
package nodetest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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

// RootHash is the root hash of the image a test node runs.
var RootHash = strings.Repeat("ab", 32)

// Secrets returns new secrets for the cluster, without a flavor.
func Secrets(t testing.TB, cluster string) clustersecrets.Secrets {
	t.Helper()
	s, err := clustersecrets.Generate(cluster, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Installed serves an installed node of the cluster that secrets belong to. It runs RootHash and
// has no config.
func Installed(t testing.TB, secrets clustersecrets.Secrets, name string) sdktest.Node {
	t.Helper()
	return Running(t, secrets, name, "")
}

// Running is like Installed, but Status reports version as the running config. An empty version
// means no config.
func Running(t testing.TB, secrets clustersecrets.Secrets, name, version string) sdktest.Node {
	t.Helper()
	return running(t, secrets, name, version, nil, nil)
}

// Delivered is like Running, but the node also has the identity and the storage section that an
// install with documents on the image tag would have recorded. Delivering documents with the same
// SystemDisk therefore changes no disk. A rotation can reissue the node's certificate and change
// the cluster CAs it accepts clients from.
func Delivered(t testing.TB, secrets clustersecrets.Secrets, name, version, tag, documents string) sdktest.Node {
	t.Helper()
	return delivered(t, secrets, name, version, tag, documents, false)
}

// Booted is like Delivered, but the ESP also has the UKI the node booted: a blessed entry of the
// image test-metal with RootHash. The node's status then includes its boot, which a disruption
// waits for.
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
		// The node applies configs: it renders outputs in place and keeps its hostname.
		s.Loader.Render.Run = outputs.Direct{}
		s.Loader.SetHostname = func(string) error { return nil }
		// Like chalkd, verify clients with the cluster CAs the node trusts now. A rotation of the
		// cluster CA changes them.
		s.ClientCAs = func() *x509.CertPool { return s.Certificate.ClientCAs() }
		if booted {
			writeFile(t, filepath.Join(s.Paths.ESP, "EFI", "Linux", "chalkos_1.efi"), string(ukitest.UKI(
				map[string]string{"IMAGE_ID": "chalkos", "IMAGE_VERSION": "", "CHALKOS_IMAGE": "test-metal", "CHALKOS_PLATFORM": "metal"},
				"init=/x usrhash="+RootHash)))
		}
	})
}

// running implements Running. identity is written to the node's slot, or {} if it is nil. setup can
// change the server before it starts.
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
	// The node runs the image test-metal with RootHash.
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

// writeFile writes content to path and creates the directory if needed.
func writeFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// Silent returns an address that accepts connections but never answers, like a node that hangs. It
// listens until the test ends.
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

// Installs records the install headers a Maintenance node received, and controls how the node
// answers.
type Installs struct {
	mu      sync.Mutex
	headers []*nodev1.InstallHeader
	answer  error
	// infos counts the Info calls. If normalAfter is set, the node answers calls beyond that number
	// in normal mode.
	infos, normalAfter int
}

// AnswerWith makes the node answer every install from now on with err. With nil it answers that it
// is installed.
func (i *Installs) AnswerWith(err error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.answer = err
}

// NormalModeAfter makes the node answer the next n Info calls as before and all later ones in
// normal mode, like a node that has rebooted into an install.
func (i *Installs) NormalModeAfter(n int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.normalAfter = i.infos + n
}

// Infos returns how many Info calls the node received.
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

// Headers returns the headers received so far, in order.
func (i *Installs) Headers() []*nodev1.InstallHeader {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]*nodev1.InstallHeader(nil), i.headers...)
}

// installHandler records the header of each Install and answers as Installs says. Its Info answers
// in normal mode; serveMaintenance uses it when Installs asks for normal mode.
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

// Maintenance serves a node in maintenance mode. Its image has the cluster CA of secrets as its
// Bootstrap CA, so it only accepts clients with a certificate from that CA. It runs the image with
// RootHash. It answers every install as installed but stays in maintenance mode. Installs has the
// headers it received.
func Maintenance(t testing.TB, secrets clustersecrets.Secrets) (sdktest.Node, *Installs) {
	t.Helper()
	return serveMaintenance(t, secrets.CA.Current.CertKey(), sdktest.Maintenance())
}

// Bootstrap is like Maintenance, but the image has ca as its Bootstrap CA, so the node only accepts
// clients with a certificate from ca.
func Bootstrap(t testing.TB, ca pki.CertKey) (sdktest.Node, *Installs) {
	t.Helper()
	return serveMaintenance(t, ca, sdktest.Maintenance())
}

// BootstrapCA returns a new Bootstrap CA called name.
func BootstrapCA(t testing.TB, name string) pki.CertKey {
	t.Helper()
	ca, err := pki.NewCA(name, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// BootstrapClient returns a bootstrap client called name from ca, like chalkbuild bootstrap-ca
// client. It is valid for one hour from issued.
func BootstrapClient(t testing.TB, ca pki.CertKey, name string, issued time.Time) pki.CertKey {
	t.Helper()
	ck, err := pki.IssueClient(ca, name, pki.RoleAdmin, time.Hour, issued)
	if err != nil {
		t.Fatal(err)
	}
	return ck
}

// Installer is like Maintenance, but the node runs the installer, which installs onto a disk.
func Installer(t testing.TB, secrets clustersecrets.Secrets) (sdktest.Node, *Installs) {
	t.Helper()
	s := sdktest.Maintenance()
	s.Installer = true
	return serveMaintenance(t, secrets.CA.Current.CertKey(), s)
}

// serveMaintenance serves s in maintenance mode and only accepts clients of ca.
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

// Reboot gives n a new self-signed certificate, as a reboot in maintenance mode would, and returns
// its fingerprint.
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

// SystemDisk and Network are node documents that the schemas of Image accept.
const (
	SystemDisk = "apiVersion: storage.chalkos.dev/v1alpha1\nkind: SystemDisk\nmetadata: {name: system}\nspec: {disk: {serial: chalk-target}}\n"
	Network    = "apiVersion: networkd.chalkos.dev/v1alpha1\nkind: Network\nmetadata: {name: 10-uplink}\nspec: {network: {address: [10.0.0.21/24]}}\n"
)

// Documents parses YAML documents separated by "---" lines into the documents of a MachineConfig.
// It panics on invalid YAML, because the text always comes from a test.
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

// InsecureRegistry returns a Registry document that allows plain HTTP to ref's registry, for the
// controller and the node. Image serves such a registry.
func InsecureRegistry(ref string) string {
	host, _, _ := strings.Cut(ref, "/")
	return "apiVersion: oci.chalkos.dev/v1alpha1\nkind: Registry\nmetadata: {name: test}\nspec: {host: \"" + host + "\", insecure: true}\n"
}

// Image pushes the image test-metal, for the platform metal and without a flavor, to an in-process
// registry. It returns the image's references by tag and by digest. The image's schemas are
// chalkos's test fixtures and accept SystemDisk and Network.
func Image(t testing.TB, rootHash string) (tag, digest string) {
	t.Helper()
	tag = ocitest.Registry(t) + "/lab/test-metal:v1"
	return tag, Push(t, tag, rootHash)
}

// Push pushes the same image as Image, with the given root hash, to the tag ref. Pushing again
// moves the tag. It returns the reference by digest.
func Push(t testing.TB, ref, rootHash string) string {
	t.Helper()
	return pushFor(t, ref, "x86-64", rootHash)
}

// PushIndex pushes the same image as Image for several architectures, and an index of them to the
// tag ref. rootHashes has the root hash of each architecture. It returns the index's reference by
// digest, and that of each architecture's image.
func PushIndex(t testing.TB, ref string, rootHashes map[string]string) (index string, images map[string]string) {
	t.Helper()
	images = map[string]string{}
	for a, rootHash := range rootHashes {
		images[a] = pushFor(t, ref+"-"+a, a, rootHash)
	}
	index, err := ociimage.PushIndex(t.Context(), ref, slices.Sorted(maps.Values(images)), ocitest.Source(t, ref))
	if err != nil {
		t.Fatal(err)
	}
	return index, images
}

// pushFor is Push for an architecture.
func pushFor(t testing.TB, ref, architecture, rootHash string) string {
	t.Helper()
	md := `{"schemaVersion": 0, "id": "chalkos", "name": "test-metal", "platform": "metal", "rootHash": "` + rootHash + `", "kinds": []}`
	img := ocitest.Image(t, ociimage.Header{ImageID: "chalkos", RootHash: rootHash, Architecture: architecture, Platform: "metal", Tag: "v1"},
		ociimage.Contract{Metadata: []byte(md), Schemas: schematest.Files(t, sdktest.Schemas...),
			Definitions: map[string][]byte{"50-state.conf": []byte("[Partition]\nLabel=state\n")}})
	return ocitest.Push(t, img, ref)
}

// fixtureDescriptor is the descriptor of the flavor in FlavoredImage. Its operation credential
// derives from fixtureCA, issues a client certificate from it and calls no hook.
const fixtureDescriptor = `{"apiVersion": "orchestration.chalkos.dev/v1alpha1", "flavor": "fixture", "commands": {"names": ["fixture"]},
  "operations": {"credential": {"help": "Issue a credential", "derivesFrom": ["fixtureCA"], "steps": [
    {"name": "credential", "engine": "issue", "issue": {"from": "fixtureCA", "usages": ["client"], "subject": {"commonName": "'alice'"}, "validity": "'720h'"},
     "output": {"name": "credential", "type": "credential", "file": {"default": "credential.pem"}}}]}}}`

// FixtureDeclarations returns the materials of FlavoredImage: one x509-ca called fixtureCA, which
// is not sent to any node.
func FixtureDeclarations() *materials.Declarations {
	return &materials.Declarations{APIVersion: materials.APIVersion, Flavor: "fixture", Materials: map[string]materials.Material{
		"fixtureCA": {Type: materials.X509CA, Subject: &materials.Subject{CommonName: "fixture"}, Algorithm: "ecdsa-p256", Lifetime: "1y"},
	}}
}

// FlavoredImage pushes the same image as Image, but with the flavor fixture: its descriptor, a hook
// table without hooks, and FixtureDeclarations. It returns the references by tag and by digest.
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
