// Package nodetest serves in-process chalkd nodes for the controller's tests: an installed node of
// a fleet's secrets and a node in maintenance mode.
package nodetest

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/chalkd"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/config/slot"
	"github.com/chalkos-dev/chalkos/pkg/contract"
	"github.com/chalkos-dev/chalkos/pkg/nodeconfig"
	"github.com/chalkos-dev/chalkos/pkg/pki"
	"github.com/chalkos-dev/chalkos/pkg/sdk/sdktest"
	"github.com/chalkos-dev/chalkos/pkg/tool/tooltest"
)

// RootHash is the root hash a test node runs.
var RootHash = strings.Repeat("ab", 32)

// Secrets is a new secrets file of the clusters, unflavored.
func Secrets(t testing.TB, clusters ...string) clustersecrets.Secrets {
	t.Helper()
	s, err := clustersecrets.Generate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clusters {
		if err := s.AddCluster(c, "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// Installed serves the installed node name of the cluster of secrets, which runs RootHash and no
// config.
func Installed(t testing.TB, secrets clustersecrets.Secrets, cluster, name string) sdktest.Node {
	t.Helper()
	return Running(t, secrets, cluster, name, "")
}

// Running is Installed with the config of the version running, as Status reports it; "" runs
// none.
func Running(t testing.TB, secrets clustersecrets.Secrets, cluster, name, version string) sdktest.Node {
	t.Helper()
	nodeCA, err := secrets.NodeCAOf(cluster)
	if err != nil {
		t.Fatal(err)
	}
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
	n := sdktest.Serve(t, withContract(t, s), secrets.OSCA, nodeCA, name, nil)
	if version != "" {
		dir, err := s.Loader.Slot()
		if err != nil {
			t.Fatal(err)
		}
		if err := slot.Write(dir, slot.Stored{Version: version, Identity: []byte("{}")}); err != nil {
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

// Maintenance serves a node in maintenance mode whose image trusts the OS CA of secrets: it
// accepts no client without a certificate of that CA, and refuses installs.
func Maintenance(t testing.TB, secrets clustersecrets.Secrets) sdktest.Node {
	t.Helper()
	return sdktest.Serve(t, withContract(t, sdktest.Maintenance()), secrets.OSCA, pki.CertKey{}, "", nil)
}

// withContract gives s a contract without schemas. sdktest's default contract copies schemas from
// chalkos's repository, which a module that depends on chalkos does not have.
func withContract(t testing.TB, s *chalkd.Server) *chalkd.Server {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, contract.SchemasDir), 0o755); err != nil {
		t.Fatal(err)
	}
	sdktest.LoadContract(t, s, dir)
	return s
}
