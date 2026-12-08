package controllers

import (
	"errors"
	"fmt"
	"testing"
	"time"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
	enginekube "github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube"
)

// A job that failed before the engine saved a record is an attempt, one refused on a degraded
// cluster a degraded one; a Lease held elsewhere and a run that saved its record are none.
func TestAttemptOf(t *testing.T) {
	at := time.Now()
	degraded := fmt.Errorf("start: %w", engine.ErrDegraded)
	if a := attemptOf(at, &notStarted{err: degraded, msg: "c: cluster health degraded"}); a == nil || !a.Degraded || a.Err != "c: cluster health degraded" || !a.At.Equal(at) {
		t.Errorf("degraded: %+v", a)
	}
	if a := attemptOf(at, &notStarted{err: errors.New("plan"), msg: "plan"}); a == nil || a.Degraded {
		t.Errorf("failed to plan: %+v", a)
	}
	for _, err := range []error{nil, &enginekube.HeldError{Lease: "l", Holder: "chalkctl/alice@x1"}, &engine.StoppedError{ID: "c-1", After: "n1"}} {
		if a := attemptOf(at, err); a != nil {
			t.Errorf("attemptOf(%v) = %+v", err, a)
		}
	}
}

// A node counts as Updating while the cluster's last run runs and the node is part way through
// it; a stopped run leaves it as it is, and no run of another ID changes it.
func TestUpdating(t *testing.T) {
	u := &v1.MachineUpdate{Run: "c-1", State: string(engine.Staging)}
	for _, tc := range []struct {
		name string
		u    *v1.MachineUpdate
		run  *v1.ClusterRun
		want bool
	}{
		{"running", u, &v1.ClusterRun{ID: "c-1", State: string(engine.Running)}, true},
		{"stopped", u, &v1.ClusterRun{ID: "c-1", State: string(engine.Stopped)}, false},
		{"another run", u, &v1.ClusterRun{ID: "c-2", State: string(engine.Running)}, false},
		{"done", &v1.MachineUpdate{Run: "c-1", State: string(engine.Done)}, &v1.ClusterRun{ID: "c-1", State: string(engine.Running)}, false},
		{"no run", u, nil, false},
		{"no update", nil, &v1.ClusterRun{ID: "c-1", State: string(engine.Running)}, false},
	} {
		if got := updating(tc.u, tc.run); got != tc.want {
			t.Errorf("%s: updating = %t", tc.name, got)
		}
	}
}
