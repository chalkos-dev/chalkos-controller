package node

import (
	"strings"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/config"
)

func TestScrubRedactsSecretValues(t *testing.T) {
	docs, err := config.Parse(strings.NewReader("apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: bgp}\nspec: {data: {password: s3cret, long: s3cret-longer}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := scrub(`field "x": "s3cret-longer" and "s3cret" are invalid`, docs)
	if want := `field "x": "<redacted>" and "<redacted>" are invalid`; got != want {
		t.Errorf("scrub = %q, want %q", got, want)
	}
}
