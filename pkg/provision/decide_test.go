package provision

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

var configMapGK = schema.GroupKind{Kind: "ConfigMap"}

// liveObject is a live object of the kind with the uid, generation and labels.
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
	// labelled carries the Provision's label, as a copy of its object does.
	labelled = map[string]string{api.LabelProvision: "workers"}
)

// ours is an object the Provision applied: it carries its label and its field manager's fields.
func ours(u *unstructured.Unstructured) *unstructured.Unstructured {
	u.SetLabels(labelled)
	u.SetManagedFields([]metav1.ManagedFieldsEntry{{Manager: workers.manager, Operation: metav1.ManagedFieldsOperationApply}})
	return u
}

func cm(uid types.UID, generation int64) *unstructured.Unstructured {
	return liveObject(configMapGK, uid, generation, nil)
}

// copied is an object someone else made with the Provision's label.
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
