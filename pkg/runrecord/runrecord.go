// Package runrecord reads the engine's run records that an older controller or chalkctl saved in
// the cluster's objects, whose schema the engine refuses.
package runrecord

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

const (
	v1alpha1 = "engine.chalkos.dev/v1alpha1"
	v1alpha2 = "engine.chalkos.dev/v1alpha2"
)

// Upgrade is the record raw in the schema v1alpha2 when it is of v1alpha1, and raw itself
// otherwise. v1alpha2 writes the generation of a fence as text. It also records the orchestration
// policies a run follows, which a record of v1alpha1 does not know: the upgraded one has none, and
// the engine refuses to resume it.
func Upgrade(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	// A generation has 64 bits, more than a float64 holds.
	dec.UseNumber()
	var rec map[string]any
	if err := dec.Decode(&rec); err != nil {
		return nil, fmt.Errorf("read the run record: %w", err)
	}
	if rec["apiVersion"] != v1alpha1 {
		return raw, nil
	}
	rec["apiVersion"] = v1alpha2
	fenceText(rec)
	resumes, _ := rec["resumes"].([]any)
	for _, r := range resumes {
		if resumed, ok := r.(map[string]any); ok {
			fenceText(resumed)
		}
	}
	return json.Marshal(rec)
}

// fenceText writes the generation of of's fence as text.
func fenceText(of map[string]any) {
	fence, _ := of["fence"].(map[string]any)
	if n, ok := fence["generation"].(json.Number); ok {
		fence["generation"] = n.String()
	}
}

// Reader reads Clusters with the record in status.run upgraded, and any other object as it is. An
// engine store that reads through it writes the upgraded record with its next save.
type Reader struct {
	client.Reader
}

// Get reads obj as the Reader within does, and upgrades a Cluster's record.
func (r Reader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if err := r.Reader.Get(ctx, key, obj, opts...); err != nil {
		return err
	}
	c, ok := obj.(*v1.Cluster)
	if !ok || c.Status.Run == nil || c.Status.Run.Record == nil {
		return nil
	}
	raw, err := Upgrade(c.Status.Run.Record.Raw)
	if err != nil {
		return fmt.Errorf("status.run of Cluster %s: %w", key, err)
	}
	c.Status.Run.Record = &apiextensionsv1.JSON{Raw: raw}
	return nil
}
