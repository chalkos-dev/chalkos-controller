package node

import (
	"encoding/json"
	"strconv"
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

// TestScrubRedactsQuotedValues redacts a value as Go's %q and JSON quote it, escaped, as well as
// it is: a multi-line PEM key and a value with a quote and a backslash.
func TestScrubRedactsQuotedValues(t *testing.T) {
	pem := "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIK1u\n-----END PRIVATE KEY-----\n"
	odd := `a"b\c<d>`
	docs := []config.Document{{APIVersion: "chalkos.dev/v1alpha1", Kind: "Secret", Name: "k", Object: map[string]any{
		"apiVersion": "chalkos.dev/v1alpha1", "kind": "Secret", "metadata": map[string]any{"name": "k"},
		"spec": map[string]any{"data": map[string]any{"key": pem, "odd": odd}},
	}}}
	inner := func(s string) string { return s[1 : len(s)-1] }
	jsonOf := func(v string) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return inner(string(b))
	}
	for _, v := range []string{pem, odd} {
		for _, form := range []string{v, inner(strconv.Quote(v)), jsonOf(v)} {
			msg := "invalid value " + form + " here"
			if got := scrub(msg, docs); got != "invalid value <redacted> here" {
				t.Errorf("scrub(%q) = %q", msg, got)
			}
		}
	}
}
