package ops_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// memOp is an Operation's status.disruption in memory.
type memOp struct {
	mu sync.Mutex
	d  v1.OperationDisruption
}

func (m *memOp) Disruption(context.Context) (*v1.OperationDisruption, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.d.DeepCopy(), nil
}

func (m *memOp) UpdateDisruption(_ context.Context, change func(*v1.OperationDisruption) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.d.DeepCopy()
	if err := change(d); err != nil {
		return err
	}
	m.d = *d
	return nil
}

// DisruptionStore keeps the record in the Operation's status and every fence it saves in the
// cluster's record too, so the cluster's next run takes a token above it.
func TestDisruptionStore(t *testing.T) {
	op := &memOp{}
	cluster := &engine.MemoryStore{}
	s := &ops.DisruptionStore{Op: op, Cluster: cluster}
	rec := &engine.Record{APIVersion: engine.APIVersion, Cluster: "lab", Fence: engine.RecordFence{Cluster: "lab", Generation: 7}}
	v, err := s.Save(t.Context(), rec, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(t.Context(), rec, "stale"); !errors.Is(err, engine.ErrConflict) {
		t.Errorf("a stale save: %v", err)
	}
	got, _, _ := cluster.Load(t.Context())
	if got == nil || got.Fence.Generation != 7 || got.Cluster != "lab" {
		t.Errorf("the cluster's record holds %+v", got)
	}
	back, version, err := s.Load(t.Context())
	if err != nil || version != v || back.Fence.Generation != 7 {
		t.Errorf("Load = %+v %q %v", back, version, err)
	}
	// A cluster record ahead of the fence stays as it is.
	ahead := &engine.Record{APIVersion: engine.APIVersion, ID: "lab-up", Cluster: "lab", Fence: engine.RecordFence{Cluster: "lab", Generation: 9}}
	_, cv, _ := cluster.Load(t.Context())
	if _, err := cluster.Save(t.Context(), ahead, cv); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(t.Context(), rec, v); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := cluster.Load(t.Context()); got.Fence.Generation != 9 || got.ID != "lab-up" {
		t.Errorf("the cluster's record went back to %+v", got)
	}
}
