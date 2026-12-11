package main

import (
	"errors"
	"flag"
	"strings"
	"testing"

	fleetv1alpha1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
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

func TestSchemeHasTheKinds(t *testing.T) {
	s, err := newScheme()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"Cluster", "MachinePool", "Machine", "MachineConfig", "Operation", "Endpoint", "ProvisionClass", "Provision"} {
		if !s.Recognizes(fleetv1alpha1.GroupVersion.WithKind(kind)) {
			t.Errorf("the scheme lacks %s", kind)
		}
	}
}

func TestRunListsTheRunFlags(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"-h"}, &out); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("run(-h) = %v", err)
	}
	for _, f := range []string{"-run-lease-duration", "-run-retry", "-run-poll", "-operation-timeout", "-operation-history", "-disruption-overdue", "-provision-resync"} {
		if !strings.Contains(out.String(), f) {
			t.Errorf("-h lists no %s:\n%s", f, out.String())
		}
	}
}

func TestLeaderElectionIsOnByDefault(t *testing.T) {
	var out strings.Builder
	if err := run([]string{"-h"}, &out); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("run(-h) = %v", err)
	}
	_, help, _ := strings.Cut(out.String(), "  -leader-elect\n")
	if help, _, _ = strings.Cut(help, "\n  -"); !strings.Contains(help, "(default true)") {
		t.Errorf("-leader-elect is not on by default:\n%s", out.String())
	}
}
