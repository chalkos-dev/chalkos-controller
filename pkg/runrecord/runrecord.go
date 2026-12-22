// Package runrecord reads engine run records that an older controller or chalkctl saved in the
// cluster's objects. The engine itself refuses their schema.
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

// Upgrade converts a run record from the schema v1alpha1 to v1alpha2. It returns records of any
// other schema unchanged.
//
// v1alpha2 stores the generation of a fence as text. It also stores the orchestration policies of a
// run. A v1alpha1 record has none, so the engine refuses to resume the upgraded record.
func Upgrade(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	// A generation has 64 bits, which do not fit into a float64.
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

// fenceText changes the generation in the fence of of to text.
func fenceText(of map[string]any) {
	fence, _ := of["fence"].(map[string]any)
	if n, ok := fence["generation"].(json.Number); ok {
		fence["generation"] = n.String()
	}
}

// Reader upgrades the record in status.run when it reads a Cluster. It returns all other objects
// unchanged. An engine store that uses it writes the upgraded record on its next save.
type Reader struct {
	client.Reader
}

// Get reads obj with the embedded Reader and upgrades the record if obj is a Cluster.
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
