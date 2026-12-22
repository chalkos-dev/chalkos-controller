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
	got := Scrub(`field "x": "s3cret-longer" and "s3cret" are invalid`, docs)
	if want := `field "x": "<redacted>" and "<redacted>" are invalid`; got != want {
		t.Errorf("Scrub = %q, want %q", got, want)
	}
}

// TestScrubRedactsQuotedValues checks that a value is redacted both as it is and as escaped by Go's
// %q and by JSON. The values are a multi-line PEM key and a value with a quote and a backslash.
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
			if got := Scrub(msg, docs); got != "invalid value <redacted> here" {
				t.Errorf("Scrub(%q) = %q", msg, got)
			}
		}
	}
}

// TestScrubReplacesOnce checks that a value that is part of the placeholder is not replaced inside
// the placeholder.
func TestScrubReplacesOnce(t *testing.T) {
	docs, err := config.Parse(strings.NewReader("apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: k}\nspec: {data: {k: e, l: red}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := Scrub("a red e", docs); got != "a <redacted> <redacted>" {
		t.Errorf("Scrub = %q", got)
	}
}

// TestScrubMergesOverlappingValues checks that two overlapping values are redacted completely, so
// the end of the longer one is not left over.
func TestScrubMergesOverlappingValues(t *testing.T) {
	docs, err := config.Parse(strings.NewReader("apiVersion: chalkos.dev/v1alpha1\nkind: Secret\nmetadata: {name: k}\nspec: {data: {k: xab, l: abcdef}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for msg, want := range map[string]string{
		"1 xabcdef 2":  "1 <redacted> 2",
		"xab abcdef":   "<redacted> <redacted>",
		"xababcdef ab": "<redacted> ab",
	} {
		if got := Scrub(msg, docs); got != want {
			t.Errorf("Scrub(%q) = %q, want %q", msg, got, want)
		}
	}
}
