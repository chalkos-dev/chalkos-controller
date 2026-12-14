package provision

import (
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
	// conflict: the live object is not the Provision's; the loop leaves it alone.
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

// owner is who the loop acts for: the Provision's name, which its objects' label carries.
type owner struct{ provision string }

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
	case prev == nil && live.GetLabels()[api.LabelProvision] != o.provision:
		return decision{action: conflict, reason: "the Provision did not make it"}
	case prev != nil && !prev.Removing && prev.Hash == want.hash && prev.Generation == live.GetGeneration():
		return decision{action: retain, uid: live.GetUID()}
	}
	return decision{action: update, uid: live.GetUID()}
}

// decideRemove decides what the loop does with an inventory entry that left the graph, given
// the live object (nil for none).
func decideRemove(_ owner, _ api.ProvisionObject, live *unstructured.Unstructured) decision {
	switch {
	case live == nil:
		return decision{action: gone}
	case live.GetDeletionTimestamp() != nil:
		return decision{action: wait}
	}
	return decision{action: remove, uid: live.GetUID()}
}
