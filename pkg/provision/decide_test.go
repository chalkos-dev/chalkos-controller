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

var ours = map[string]string{api.LabelProvision: "workers"}

func TestDecideApply(t *testing.T) {
	entry := &api.ProvisionObject{Kind: "ConfigMap", Name: "a", Hash: "h1", Generation: 1}
	removing := &api.ProvisionObject{Kind: "ConfigMap", Name: "a", Hash: "h1", Generation: 1, Removing: true}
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
		{"deleted Machine of the inventory is gone", machineGK, "h1", entry, deleting(liveObject(machineGK, "u1", 1, ours)), decision{action: gone}},
		{"foreign object conflicts", configMapGK, "h1", nil, liveObject(configMapGK, "u1", 1, nil),
			decision{action: conflict, reason: "the Provision did not make it"}},
		{"labelled object without an entry is applied", configMapGK, "h1", nil, liveObject(configMapGK, "u1", 1, ours), decision{action: update, uid: "u1"}},
		{"unchanged object is retained", configMapGK, "h1", entry, liveObject(configMapGK, "u1", 1, ours), decision{action: retain, uid: "u1"}},
		{"new hash is applied", configMapGK, "h2", entry, liveObject(configMapGK, "u1", 1, ours), decision{action: update, uid: "u1"}},
		{"new generation is applied", configMapGK, "h1", entry, liveObject(configMapGK, "u1", 2, ours), decision{action: update, uid: "u1"}},
		{"object back in the graph is applied", configMapGK, "h1", removing, liveObject(configMapGK, "u1", 1, ours), decision{action: update, uid: "u1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := decideApply(owner{provision: "workers"}, rendered{gk: tc.gk, hash: tc.hash}, tc.prev, tc.live)
			if got != tc.want {
				t.Errorf("decision = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDecideRemove(t *testing.T) {
	entry := api.ProvisionObject{Kind: "ConfigMap", Name: "a", Removing: true}
	for _, tc := range []struct {
		name string
		live *unstructured.Unstructured
		want decision
	}{
		{"missing object is gone", nil, decision{action: gone}},
		{"deleted object waits", deleting(liveObject(configMapGK, "u1", 1, ours)), decision{action: wait}},
		{"live object is removed", liveObject(configMapGK, "u1", 1, ours), decision{action: remove, uid: "u1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decideRemove(owner{provision: "workers"}, entry, tc.live); got != tc.want {
				t.Errorf("decision = %+v, want %+v", got, tc.want)
			}
		})
	}
}
