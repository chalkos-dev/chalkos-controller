package runs_test

import (
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// Each node gets its record of the last stage that took it; a stage that has not reached it
// yet leaves it where an earlier stage put it.
func TestUpdates(t *testing.T) {
	sent := time.Date(2026, 12, 8, 10, 2, 40, 0, time.UTC)
	rec := &engine.Record{ID: "c-20261208-4", Plan: []engine.Stage{
		{Stage: "control-plane", Delivery: engine.DeliveryLive, Nodes: map[string]*engine.NodeRecord{
			"cp1": {State: engine.Done},
			"w1":  {State: engine.Done},
		}},
		{Stage: "images", Delivery: engine.DeliveryReboot, Nodes: map[string]*engine.NodeRecord{
			"cp1": {State: engine.Rebooting, Step: "ensure-booted", Dispatched: sent},
			"w1":  {State: engine.Pending},
		}},
	}}
	u := runs.Updates(rec)
	if got := u["cp1"]; got.Run != "c-20261208-4" || got.Delivery != "reboot" || got.State != "Rebooting" || got.Step != "ensure-booted" || !got.Dispatched.Time.Equal(sent) {
		t.Errorf("cp1 = %+v", got)
	}
	if got := u["w1"]; got.State != "Done" || got.Delivery != "live" {
		t.Errorf("w1 = %+v", got)
	}
	if !runs.Active(u["cp1"].State) || runs.Active(u["w1"].State) || runs.Active("Pending") || runs.Active("Failed") {
		t.Error("Active")
	}
	if len(runs.Updates(&engine.Record{Fence: engine.RecordFence{Generation: 3}})) != 0 || len(runs.Updates(nil)) != 0 {
		t.Error("a record without a run has no updates")
	}
}
