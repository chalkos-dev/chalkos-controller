package main

import (
	"strings"
	"testing"
)

func TestRunPrintsVersion(t *testing.T) {
	var out strings.Builder
	run(&out)
	if got, want := out.String(), "chalkos-controller "+version+"\n"; got != want {
		t.Fatalf("run() printed %q, want %q", got, want)
	}
}
