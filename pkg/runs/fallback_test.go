package runs

import (
	"strings"
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets/secretstest"
	"github.com/chalkos-dev/chalkos/pkg/storage"
)

// A new encrypted volume gets the node's recovery key from the secrets store, or no secret if it
// has no fallback. A password is refused.
func TestFallback(t *testing.T) {
	secrets := secretstest.Cluster(t, "lab", time.Now())
	env := Env{Secrets: &secrets}
	want, err := clustersecrets.RecoveryKey(secrets.RecoverySecret, "n1")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := env.fallback(t.Context(), "n1", storage.FallbackRecoveryKey); err != nil || got != want {
		t.Errorf("recovery key %q, %v; want %q", got, err, want)
	}
	if got, err := env.fallback(t.Context(), "n1", storage.FallbackNone); err != nil || got != "" {
		t.Errorf("none: %q, %v", got, err)
	}
	if _, err := env.fallback(t.Context(), "n1", storage.FallbackPassword); err == nil || !strings.Contains(err.Error(), "password") {
		t.Errorf("password: %v", err)
	}
	if _, err := (Env{}).fallback(t.Context(), "n1", storage.FallbackRecoveryKey); err == nil {
		t.Error("a recovery key without a secrets store")
	}
}
