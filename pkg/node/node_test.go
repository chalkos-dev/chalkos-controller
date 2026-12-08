package node_test

import (
	"context"
	"crypto/tls"
	"errors"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/sdk"

	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

func admin(t *testing.T, s clustersecrets.Secrets) *tls.Certificate {
	t.Helper()
	cert, err := sdk.AdminCertificate(s, node.ClientName, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// TestObserveReadsTheInstalledNode reads the image an installed node runs and its certificate's
// expiry, verified by the fleet's OS CA and the cluster's node CA.
func TestObserveReadsTheInstalledNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, secrets, "c", "n1")
	o, err := node.Observe(t.Context(), n.Addr, secrets, "c", "n1", admin(t, secrets))
	if err != nil {
		t.Fatal(err)
	}
	if o.RootHash != nodetest.RootHash || !o.CertificateNotAfter.After(time.Now()) || o.Running != "" {
		t.Errorf("observation = %+v", o)
	}
}

// TestObserveAMaintenanceNode tells a node in maintenance mode by sdk.ErrNotInstalled.
func TestObserveAMaintenanceNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n, _ := nodetest.Maintenance(t, secrets)
	if _, err := node.Observe(t.Context(), n.Addr, secrets, "c", "n1", admin(t, secrets)); !errors.Is(err, sdk.ErrNotInstalled) {
		t.Errorf("Observe = %v, want ErrNotInstalled", err)
	}
}

// TestObserveAnotherNode tells a node installed under another name by sdk.ErrOtherNode.
func TestObserveAnotherNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, secrets, "c", "n2")
	if _, err := node.Observe(t.Context(), n.Addr, secrets, "c", "n1", admin(t, secrets)); !errors.Is(err, sdk.ErrOtherNode) {
		t.Errorf("Observe = %v, want ErrOtherNode", err)
	}
}

// TestObserveANodeOfAnotherFleet refuses a node whose certificate another fleet's CA issued.
func TestObserveANodeOfAnotherFleet(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Installed(t, nodetest.Secrets(t, "c"), "c", "n1")
	_, err := node.Observe(t.Context(), n.Addr, secrets, "c", "n1", admin(t, secrets))
	if err == nil || errors.Is(err, sdk.ErrNotInstalled) || errors.Is(err, sdk.ErrOtherNode) {
		t.Errorf("Observe = %v, want a verification error", err)
	}
}

// TestObserveReadsTheRunningConfig reads the version of the config the node runs.
func TestObserveReadsTheRunningConfig(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	n := nodetest.Running(t, secrets, "c", "n1", "v1")
	o, err := node.Observe(t.Context(), n.Addr, secrets, "c", "n1", admin(t, secrets))
	if err != nil {
		t.Fatal(err)
	}
	if o.Running != "v1" {
		t.Errorf("running config %q, want v1", o.Running)
	}
}

// TestObserveASilentNode gives up on a node that accepts the connection and never answers once
// the context ends.
func TestObserveASilentNode(t *testing.T) {
	secrets := nodetest.Secrets(t, "c")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := node.Observe(ctx, nodetest.Silent(t), secrets, "c", "n1", admin(t, secrets))
	if err == nil {
		t.Error("Observe of a node that never answers succeeded")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Observe took %s with a deadline of 200ms", took)
	}
}
