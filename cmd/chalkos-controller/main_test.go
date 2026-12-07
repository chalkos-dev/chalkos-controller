package main

import (
	"strings"
	"testing"

	fleetv1alpha1 "github.com/chalkos-dev/chalkos-controller/api/v1alpha1"
)

func TestRunPrintsVersion(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"-version"}, &out); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "chalkos-controller "+version+"\n"; got != want {
		t.Fatalf("run(-version) printed %q, want %q", got, want)
	}
}

func TestSchemeHasFleetKinds(t *testing.T) {
	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"Fleet", "Cluster", "MachinePool", "Machine", "MachineConfig"} {
		if !s.Recognizes(fleetv1alpha1.GroupVersion.WithKind(kind)) {
			t.Errorf("the scheme lacks %s", kind)
		}
	}
}
