// Package nodetest serves in-process chalkd nodes for the controller's tests: an installed node of
// a fleet's secrets and a node in maintenance mode.
package nodetest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	nodev1 "github.com/chalkos-dev/chalkos/pkg/api/node/v1"
	"github.com/chalkos-dev/chalkos/pkg/chalkd"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/contract"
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

// Installed serves the installed node name of the cluster of secrets, which runs RootHash.
func Installed(t testing.TB, secrets clustersecrets.Secrets, cluster, name string) sdktest.Node {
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
	// sdktest.Serve writes these: the image test-metal, booting RootHash.
	s.Paths.OSRelease, s.Paths.Cmdline = "", ""
	return sdktest.Serve(t, withContract(t, s), secrets.OSCA, nodeCA, name, nil)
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
