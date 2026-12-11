package ops

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"
)

// DisruptionOp is where a DisruptionStore reads and writes the Operation's status.disruption.
type DisruptionOp interface {
	// Disruption reads status.disruption past any cache; nil without one.
	Disruption(ctx context.Context) (*v1.OperationDisruption, error)
	// UpdateDisruption changes status.disruption with change, on the status as it reads it anew
	// for each attempt; change's error ends it with nothing written.
	UpdateDisruption(ctx context.Context, change func(*v1.OperationDisruption) error) error
}

// DisruptionStore is an engine.Store on an Operation's status.disruption.record, with the
// optimistic versions of the cluster's RunStore in status.disruption.version. Each fence it saves
// goes into the cluster's record as well: the cluster's record keeps the last token any executor
// took, which its next run takes a token above.
type DisruptionStore struct {
	Op      DisruptionOp
	Cluster engine.Store
	// OnTrail hears each trail entry; nil drops them.
	OnTrail func(engine.TrailEntry)
}

var _ engine.Store = (*DisruptionStore)(nil)

// Load reads the record in status.disruption.
func (s *DisruptionStore) Load(ctx context.Context) (*engine.Record, string, error) {
	d, err := s.Op.Disruption(ctx)
	if err != nil {
		return nil, "", err
	}
	return disruptionRecord(d)
}

// disruptionRecord is the record d holds and its version; nil and "" without one.
func disruptionRecord(d *v1.OperationDisruption) (*engine.Record, string, error) {
	if d == nil || d.Record == nil {
		return nil, "", nil
	}
	var rec engine.Record
	if err := json.Unmarshal(d.Record.Raw, &rec); err != nil {
		return nil, "", fmt.Errorf("the run record in status.disruption: %w", err)
	}
	return &rec, strconv.FormatInt(d.Version, 10), nil
}

// Save writes rec into status.disruption unless the record there moved on from version, an
// error that wraps engine.ErrConflict then, and raises the cluster's record to its fence.
func (s *DisruptionStore) Save(ctx context.Context, rec *engine.Record, version string) (string, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	var saved int64
	if err := s.Op.UpdateDisruption(ctx, func(d *v1.OperationDisruption) error {
		current := ""
		if d.Record != nil {
			current = strconv.FormatInt(d.Version, 10)
		}
		if current != version {
			return engine.ErrConflict
		}
		d.Version++
		d.Record, saved = &apiextensionsv1.JSON{Raw: raw}, d.Version
		return nil
	}); err != nil {
		return "", err
	}
	if err := s.raise(ctx, rec.Fence); err != nil {
		return "", err
	}
	return strconv.FormatInt(saved, 10), nil
}

// raise saves f as the cluster's record's fence when it is newer, again once after another
// writer's conflict.
func (s *DisruptionStore) raise(ctx context.Context, f engine.RecordFence) error {
	if f.Generation == 0 {
		return nil
	}
	var err error
	for range 2 {
		var (
			rec     *engine.Record
			version string
		)
		if rec, version, err = s.Cluster.Load(ctx); err != nil {
			return err
		}
		if rec == nil {
			rec = &engine.Record{APIVersion: engine.APIVersion}
		}
		if rec.Fence.Generation >= f.Generation {
			return nil
		}
		rec.Cluster, rec.Fence = cmp.Or(rec.Cluster, f.Cluster), f
		if _, err = s.Cluster.Save(ctx, rec, version); !errors.Is(err, engine.ErrConflict) {
			break
		}
	}
	if err != nil {
		return fmt.Errorf("raise the cluster's run record to fence %s: %w", f, err)
	}
	return nil
}

// Trail hands the entry to OnTrail.
func (s *DisruptionStore) Trail(_ context.Context, e engine.TrailEntry) error {
	if s.OnTrail != nil {
		s.OnTrail(e)
	}
	return nil
}
