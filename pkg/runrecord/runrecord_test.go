package runrecord_test

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"

	"github.com/chalkos-dev/chalkos-controller/pkg/runrecord"
)

// A v1alpha1 record can be read in the engine's schema. Its fences keep all 64 bits, its other
// fields do not change, and it has no orchestration policy.
func TestUpgradeReadsAnOlderRecord(t *testing.T) {
	raw, err := runrecord.Upgrade([]byte(`{"apiVersion": "engine.chalkos.dev/v1alpha1", "id": "c-1", "cluster": "c", "kind": "deliver",
		"state": "Stopped", "fence": {"cluster": "c", "generation": 18446744073709551615, "executor": "controller/a"},
		"inputs": {"maxUnavailable": 2}, "plan": [{"stage": "deliver", "nodes": {"n1": {"state": "Done"}}}],
		"resumes": [{"at": "2026-12-08T10:14:03Z", "fence": {"cluster": "c", "generation": 3}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var rec engine.Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Fence != (engine.RecordFence{Cluster: "c", Generation: math.MaxUint64, Executor: "controller/a"}) {
		t.Errorf("fence %+v", rec.Fence)
	}
	if len(rec.Resumes) != 1 || rec.Resumes[0].Fence.Generation != 3 {
		t.Errorf("resumes %+v", rec.Resumes)
	}
	if rec.ID != "c-1" || rec.State != engine.Stopped || rec.Inputs.MaxUnavailable != 2 || rec.Plan[0].Nodes["n1"].State != engine.Done || rec.Policies != nil {
		t.Errorf("record %+v", rec)
	}
}

// A record of any other schema does not change, so the engine can read or refuse it. A record that
// is not JSON returns an error.
func TestUpgradeLeavesOtherRecords(t *testing.T) {
	for _, raw := range []string{
		`{"apiVersion": "engine.chalkos.dev/v1alpha2", "fence": {"cluster": "c", "generation": "3"}}`,
		`{"apiVersion": "engine.chalkos.dev/v9", "fence": {"generation": 3}}`,
	} {
		if got, err := runrecord.Upgrade([]byte(raw)); err != nil || string(got) != raw {
			t.Errorf("Upgrade(%s) = %s, %v", raw, got, err)
		}
	}
	if _, err := runrecord.Upgrade([]byte(`{`)); err == nil {
		t.Error("a truncated record is no error")
	}
}
