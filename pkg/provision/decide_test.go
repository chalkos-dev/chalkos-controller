package provision

import (
	"maps"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// liveObject returns a live object with the given kind, uid, generation and labels.
func liveObject(gk schema.GroupKind, uid types.UID, generation int64, labels map[string]string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(gk.WithVersion("v1"))
	u.SetName("a")
	u.SetUID(uid)
	u.SetGeneration(generation)
	u.SetLabels(labels)
	return u
}

func deleting(u *unstructured.Unstructured) *unstructured.Unstructured {
	now := metav1.Now()
	u.SetDeletionTimestamp(&now)
	return u
}

var (
	workers = owner{provision: "workers", manager: "fleet.chalkos.dev/provision/workers"}
	// labelled is the Provision's label. A copy of one of its objects has it too.
	labelled = map[string]string{api.LabelProvision: "workers"}
)

// ours turns u into an object the Provision applied, with its label and fields of its field
// manager.
func ours(u *unstructured.Unstructured) *unstructured.Unstructured {
	u.SetLabels(labelled)
	u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: workers.manager, Operation: metav1.ManagedFieldsOperationApply}})
	return u
}

func cm(uid types.UID, generation int64) *unstructured.Unstructured {
	return liveObject(configMapGK, uid, generation, nil)
}

// copied turns u into an object that someone else created with the Provision's label.
func copied(u *unstructured.Unstructured) *unstructured.Unstructured {
	u.SetLabels(labelled)
	return u
}

func TestDecideApply(t *testing.T) {
	entry := &api.ProvisionObject{Kind: "ConfigMap", Name: "a", UID: "u1", Hash: "h1", Generation: 1}
	removing := &api.ProvisionObject{Kind: "ConfigMap", Name: "a", UID: "u1", Hash: "h1", Generation: 1, Removing: true}
	uidless := &api.ProvisionObject{Kind: "ConfigMap", Name: "a", Hash: "h1", Generation: 1}
	machine := func(uid types.UID) *unstructured.Unstructured { return liveObject(machineGK, uid, 1, nil) }
	for _, tc := range []struct {
		name string
		gk   schema.GroupKind
		hash string
		prev *api.ProvisionObject
		live *unstructured.Unstructured
		want decision
	}{
		{"missing object is made", configMapGK, "h1", nil, nil, decision{action: create}},
		{"missing object of the inventory is made again", configMapGK, "h1", entry, nil, decision{action: create}},
		{"missing Machine of the inventory is gone", machineGK, "h1", entry, nil, decision{action: gone}},
		{"deleted Machine of the inventory is gone", machineGK, "h1", entry, deleting(ours(machine("u1"))), decision{action: gone}},
		{"foreign object conflicts", configMapGK, "h1", nil, cm("u1", 1),
			decision{action: conflict, reason: "the Provision did not make it"}},
		{"object with a copied label conflicts", configMapGK, "h1", nil, copied(cm("u1", 1)),
			decision{action: conflict, reason: "the Provision did not make it"}},
		{"object the Provision applied without recording it is adopted", configMapGK, "h1", nil, ours(cm("u1", 1)), decision{action: update, uid: "u1"}},
		{"unchanged object is retained", configMapGK, "h1", entry, ours(cm("u1", 1)), decision{action: retain, uid: "u1"}},
		{"new hash is applied", configMapGK, "h2", entry, ours(cm("u1", 1)), decision{action: update, uid: "u1"}},
		{"new generation is applied", configMapGK, "h1", entry, ours(cm("u1", 2)), decision{action: update, uid: "u1"}},
		{"object back in the graph is applied", configMapGK, "h1", removing, ours(cm("u1", 1)), decision{action: update, uid: "u1"}},
		{"replacement of equal generation and copied labels conflicts", configMapGK, "h1", entry, copied(cm("u2", 1)),
			decision{action: conflict, reason: "it replaced the Provision's object of uid u1"}},
		{"replacement conflicts before a spec change", configMapGK, "h2", entry, copied(cm("u2", 1)),
			decision{action: conflict, reason: "it replaced the Provision's object of uid u1"}},
		{"object the Provision made again without recording it is adopted", configMapGK, "h1", entry, ours(cm("u2", 1)), decision{action: update, uid: "u2"}},
		{"Machine of another uid conflicts, as Machines are never made again", machineGK, "h1", entry, ours(machine("u2")),
			decision{action: conflict, reason: "it replaced the Provision's object of uid u1"}},
		{"object of an entry without a uid conflicts", configMapGK, "h1", uidless, ours(cm("u1", 1)),
			decision{action: conflict, reason: "its inventory entry records no uid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := decideApply(workers, rendered{gk: tc.gk, hash: tc.hash}, tc.prev, tc.live)
			if got != tc.want {
				t.Errorf("decision = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Drift means that a field the Provision applies is missing from the live object or has a different
// value, whether or not the generation changed. Fields that only the live object has are not drift,
// such as defaults, status and the fields of other managers.
//
// The API server may drop an empty field of a struct, here spec, but it keeps every entry of a map,
// such as labels or a ConfigMap's data. A missing map entry is therefore drift even if its value is
// empty.
func TestDecideApplyDrift(t *testing.T) {
	entry := &api.ProvisionObject{Kind: "ConfigMap", Name: "a", UID: "u1", Hash: "h1", Generation: 1}
	labels := map[string]string{api.LabelProvision: "workers", "pool": "w", "blank": ""}
	rendered := rendered{gk: configMapGK, hash: "h1", object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "a", "labels": map[string]any{api.LabelProvision: "workers", "pool": "w", "blank": ""}},
		"spec":     map[string]any{"zone": "a", "replicas": float64(2), "empty": map[string]any{}, "off": false, "list": []any{"x"}},
		"data":     map[string]any{"zone": "a", "blank": ""},
		"status":   map[string]any{"phase": "rendered"}}}
	spec := map[string]any{"zone": "a", "replicas": int64(2), "list": []any{"x"}}
	data := map[string]any{"zone": "a", "blank": ""}
	with := func(m map[string]any, k string, v any) map[string]any {
		m = maps.Clone(m)
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
		return m
	}
	without := func(k string) map[string]string {
		m := maps.Clone(labels)
		delete(m, k)
		return m
	}
	for _, tc := range []struct {
		name       string
		labels     map[string]string
		spec, data map[string]any
		want       action
	}{
		{"as applied", labels, spec, data, retain},
		{"with another manager's field", labels, with(spec, "extra", "b"), data, retain},
		{"edited", labels, with(spec, "zone", "b"), data, update},
		{"missing a field", labels, with(spec, "zone", nil), data, update},
		{"of another number", labels, with(spec, "replicas", int64(3)), data, update},
		{"of another list", labels, with(spec, "list", []any{"x", "y"}), data, update},
		{"without a label", without("pool"), spec, data, update},
		{"without an empty label", without("blank"), spec, data, update},
		{"without an empty data entry", labels, spec, with(data, "blank", nil), update},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := ours(cm("u1", 1))
			live.SetLabels(tc.labels)
			live.Object["spec"], live.Object["data"] = tc.spec, tc.data
			if got := decideApply(workers, rendered, entry, live); got.action != tc.want {
				t.Errorf("action = %v, want %v", got.action, tc.want)
			}
		})
	}
}

func TestDecideRemove(t *testing.T) {
	entry := api.ProvisionObject{Kind: "ConfigMap", Name: "a", UID: "u1", Removing: true}
	machine := api.ProvisionObject{APIVersion: "fleet.chalkos.dev/v1alpha1", Kind: "Machine", Name: "a", UID: "u1", Removing: true}
	for _, tc := range []struct {
		name  string
		entry api.ProvisionObject
		live  *unstructured.Unstructured
		want  decision
	}{
		{"missing object is gone", entry, nil, decision{action: gone}},
		{"deleted object waits", entry, deleting(ours(cm("u1", 1))), decision{action: wait}},
		{"live object is removed by its recorded uid", entry, ours(cm("u1", 1)), decision{action: remove, uid: "u1"}},
		{"replacement with copied labels is left alone", entry, copied(cm("u2", 1)),
			decision{action: conflict, reason: "it replaced the Provision's object of uid u1"}},
		{"object the Provision made again without recording it is removed", entry, ours(cm("u2", 1)), decision{action: remove, uid: "u2"}},
		{"Machine of another uid is left alone", machine, ours(liveObject(machineGK, "u2", 1, nil)),
			decision{action: conflict, reason: "it replaced the Provision's object of uid u1"}},
		{"object of an entry without a uid is left alone", api.ProvisionObject{Kind: "ConfigMap", Name: "a", Removing: true}, ours(cm("u1", 1)),
			decision{action: conflict, reason: "its inventory entry records no uid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideRemove(workers, tc.entry, tc.live); got != tc.want {
				t.Errorf("decision = %+v, want %+v", got, tc.want)
			}
		})
	}
}
