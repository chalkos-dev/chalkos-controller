package provision

import (
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// action is what the loop does with one object.
type action int

const (
	// create: no object of the name lives; apply makes it.
	create action = iota
	// update: apply the rendered object over the live one.
	update
	// retain: the live object is as the Provision last applied it; nothing is written.
	retain
	// conflict: the live object is not the Provision's, such as one that replaced it; the loop
	// leaves it alone.
	conflict
	// gone: the object someone deleted is not made again, and its entry goes.
	gone
	// remove: delete the live object.
	remove
	// wait: the object stays for now: it is being deleted already.
	wait
)

// decision is what the loop does with one object, and why.
type decision struct {
	action action
	// uid is the uid the live object must have for a write or a delete; empty for a create.
	uid types.UID
	// reason says why, for a conflict.
	reason string
}

// owner is who the loop acts for: the Provision whose name its objects' label carries, and its
// field manager.
type owner struct{ provision, manager string }

func ownerOf(p *api.Provision) owner { return owner{provision: p.Name, manager: fieldManager(p)} }

// owns reports whether the Provision applied live: it carries the Provision's label and fields of
// its field manager. A copy of the object, such as one restored from a backup, carries the label
// alone.
func (o owner) owns(live *unstructured.Unstructured) bool {
	return live.GetLabels()[api.LabelProvision] == o.provision &&
		slices.ContainsFunc(live.GetManagedFields(), func(f metav1.ManagedFieldsEntry) bool { return f.Manager == o.manager })
}

// identify decides whether live is the object the inventory entry names, nil for none. It returns
// the uid the loop writes against, or why live is not the Provision's. The entry's uid decides;
// an object of another uid is the Provision's only if the loop made it again after its object
// was deleted, before it recorded the new uid. An entry without a uid, as an older controller
// wrote it, names no object. An object without an entry, which the loop applied before it
// recorded it, takes the live object's uid if the Provision owns it.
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

// rendered is what the graph rendered for one object.
type rendered struct {
	gk schema.GroupKind
	// hash is the SHA-256 of the object the loop would apply.
	hash string
}

// decideApply decides what the loop does with an object the graph rendered, given the
// inventory's entry of it (nil for none) and the live object (nil for none).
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
	case prev != nil && prev.UID == uid && !prev.Removing && prev.Hash == want.hash && prev.Generation == live.GetGeneration():
		return decision{action: retain, uid: uid}
	}
	return decision{action: update, uid: uid}
}

// decideRemove decides what the loop does with an inventory entry that left the graph, given
// the live object (nil for none). An object that is not the entry's is left alone.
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

// gkOf is the group and kind of an inventory entry.
func gkOf(o api.ProvisionObject) schema.GroupKind {
	gv, _ := schema.ParseGroupVersion(o.APIVersion)
	return schema.GroupKind{Group: gv.Group, Kind: o.Kind}
}
