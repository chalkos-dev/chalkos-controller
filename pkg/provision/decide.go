package provision

import (
	"fmt"
	"maps"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// action is what the loop does with an object.
type action int

const (
	// create: there is no live object with this name, so apply creates it.
	create action = iota
	// update: apply the rendered object over the live one.
	update
	// retain: the live object is still as the Provision last applied it, so nothing is written.
	retain
	// conflict: the live object belongs to someone else, for example because it replaced the
	// Provision's. The loop does not touch it.
	conflict
	// gone: someone deleted the object. It is not created again, and its inventory entry is
	// removed.
	gone
	// remove: delete the live object.
	remove
	// wait: the object is already being deleted.
	wait
)

// decision is what the loop does with an object, and why.
type decision struct {
	action action
	// uid is the uid the live object must have for a write or delete. It is empty for a create.
	uid types.UID
	// reason explains a conflict.
	reason string
}

// owner identifies the Provision the loop acts for: its name, which is in the label of its objects,
// and its field manager.
type owner struct{ provision, manager string }

func ownerOf(p *api.Provision) owner { return owner{provision: p.Name, manager: fieldManager(p)} }

// owns reports whether the Provision applied the live object. The label is not enough, because a
// copy, for example from a backup, has it too. The object must also have fields of the Provision's
// field manager.
func (o owner) owns(live *unstructured.Unstructured) bool {
	return live.GetLabels()[api.LabelProvision] == o.provision &&
		slices.ContainsFunc(live.GetManagedFields(), func(f metav1.ManagedFieldsEntry) bool { return f.Manager == o.manager })
}

// identify decides whether live is the Provision's object. prev is its inventory entry, or nil if
// there is none. It returns the uid to write against, or the reason why the object is not the
// Provision's.
//
// If the entry has the uid of the live object, it is the Provision's. With a different uid, it is
// only the Provision's if the loop created it again after a deletion and did not get to record the
// new uid. An entry without a uid, written by an older controller, matches no object. If there is
// no entry, the loop may have applied the object without recording it, so the object counts if the
// Provision owns it.
func (o owner) identify(gk schema.GroupKind, prev *api.ProvisionObject, live *unstructured.Unstructured) (types.UID, string) {
	uid := live.GetUID()
	switch {
	case prev != nil && prev.UID == "":
		return "", "its inventory entry records no uid"
	case prev != nil && prev.UID == uid:
		return uid, ""
	case prev != nil && (!recreated(gk) || !o.owns(live)):
		return "", fmt.Sprintf("it replaced the Provision's object of uid %s", prev.UID)
	case !o.owns(live):
		return "", "the Provision did not make it"
	}
	return uid, ""
}

// rendered is an object as the graph rendered it.
type rendered struct {
	gk schema.GroupKind
	// hash is the SHA-256 of the object the loop would apply.
	hash string
	// object is the object the loop would apply.
	object map[string]any
}

// decideApply decides what to do with an object that the graph rendered. prev is its inventory
// entry and live the current object. Either can be nil.
func decideApply(o owner, want rendered, prev *api.ProvisionObject, live *unstructured.Unstructured) decision {
	switch {
	case prev != nil && !recreated(want.gk) && (live == nil || live.GetDeletionTimestamp() != nil):
		return decision{action: gone}
	case live == nil:
		return decision{action: create}
	}
	uid, why := o.identify(want.gk, prev, live)
	switch {
	case why != "":
		return decision{action: conflict, reason: why}
	case prev != nil && prev.UID == uid && !prev.Removing && prev.Hash == want.hash && prev.Generation == live.GetGeneration() &&
		!drifted(want.gk, live.Object, want.object):
		return decision{action: retain, uid: uid}
	}
	return decision{action: update, uid: uid}
}

// decideRemove decides what to do with an inventory entry that is not in the graph any more. live
// is the current object, or nil. Objects that belong to someone else are not removed.
func decideRemove(o owner, entry api.ProvisionObject, live *unstructured.Unstructured) decision {
	if live == nil {
		return decision{action: gone}
	}
	uid, why := o.identify(gkOf(entry), &entry, live)
	switch {
	case why != "":
		return decision{action: conflict, reason: why}
	case live.GetDeletionTimestamp() != nil:
		return decision{action: wait}
	}
	return decision{action: remove, uid: uid}
}

// gkOf returns the group and kind of an inventory entry.
func gkOf(o api.ProvisionObject) schema.GroupKind {
	gv, _ := schema.ParseGroupVersion(o.APIVersion)
	return schema.GroupKind{Group: gv.Group, Kind: o.Kind}
}

// drifted reports whether a field the loop applies is missing from the live object or has a
// different value, for example because someone removed a label or edited data. Such changes do not
// always raise the generation. Fields that only the live object has are not drift, such as
// defaults, status and the fields of other managers.
func drifted(gk schema.GroupKind, live, want map[string]any) bool {
	owned := maps.Clone(want)
	delete(owned, "status")
	return !covers(gk, live, owned, nil)
}

// covers reports whether live has every field of want at path. It allows for how the API server
// returns objects: numbers can have another type, and an empty struct field can be missing. An
// entry of a map must always be there.
func covers(gk schema.GroupKind, live, want any, path []string) bool {
	switch w := want.(type) {
	case map[string]any:
		l, _ := live.(map[string]any)
		entries := holdsEntries(gk, path)
		for k, v := range w {
			if lv, ok := l[k]; ok && covers(gk, lv, v, append(slices.Clip(path), k)) || !ok && !entries && empty(v) {
				continue
			}
			return false
		}
		return true
	case []any:
		l, _ := live.([]any)
		if len(l) != len(w) {
			return false
		}
		for i := range w {
			if !covers(gk, l[i], w[i], append(slices.Clip(path), "*")) {
				return false
			}
		}
		return true
	}
	if wn, ok := number(want); ok {
		ln, ok := number(live)
		return ok && ln == wn
	}
	return live == want
}

// holdsEntries reports whether the field at path is a map with arbitrary keys: labels, annotations,
// or the data of a ConfigMap or Secret. The API server keeps empty values in those, but may drop
// empty fields of a struct.
func holdsEntries(gk schema.GroupKind, path []string) bool {
	n := len(path)
	switch {
	case n >= 2 && path[n-2] == "metadata" && (path[n-1] == "labels" || path[n-1] == "annotations"):
		return true
	case n == 1 && (gk == configMapGK || gk == secretGK):
		return path[0] == "data" || path[0] == "binaryData" || path[0] == "stringData"
	}
	return false
}

// number returns v as a float64 if it is a number.
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case int64:
		return float64(n), true
	case float64:
		return n, true
	case int:
		return float64(n), true
	}
	return 0, false
}

// empty reports whether v is a value the API server may drop: nil, false, zero, or an empty string,
// map or list.
func empty(v any) bool {
	switch e := v.(type) {
	case nil:
		return true
	case map[string]any:
		return len(e) == 0
	case []any:
		return len(e) == 0
	case string:
		return e == ""
	case bool:
		return !e
	}
	n, ok := number(v)
	return ok && n == 0
}
