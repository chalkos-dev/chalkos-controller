package ops

import (
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/operation"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
)

// VersionsNow returns the current versions in the store of the materials in recorded. Materials
// missing from the store are left out, and operation.Changed treats them as changed.
func VersionsNow(s clustersecrets.Secrets, recorded []v1.MaterialVersion) []operation.MaterialVersion {
	var now []operation.MaterialVersion
	for _, r := range recorded {
		if v, err := operation.Versions(s, []string{r.Name}); err == nil {
			now = append(now, v...)
		}
	}
	return now
}

// StaleOf returns the Stale condition of a run Operation. now has the current versions of its
// materials in the cluster's store. target is the rotation recorded in the store, used in the
// message, or "" if there is none.
//
// The condition is False with ReasonCurrent if the recorded versions match now. Otherwise it is
// True. It keeps a reason that a refresh has set (Refreshing, RefreshFailed or NotRefreshable) and
// uses MaterialsChanged in all other cases. ok is false if the Operation has no recorded versions
// and therefore no Stale condition.
func StaleOf(o Op, now []operation.MaterialVersion, target string) (status metav1.ConditionStatus, reason, message string, ok bool) {
	if o.Spec.Run == nil || len(o.Status.Materials) == 0 {
		return "", "", "", false
	}
	recorded := SDKVersions(o.Status.Materials)
	changed := operation.Changed(recorded, now)
	if len(changed) == 0 {
		return metav1.ConditionFalse, ReasonCurrent, "the outputs were made from the materials as the cluster holds them now", true
	}
	var parts, issuers []string
	for _, name := range changed {
		if i := slices.IndexFunc(now, func(v operation.MaterialVersion) bool { return v.Name == name }); i < 0 {
			parts = append(parts, name+" is gone from the cluster's secrets")
		} else {
			parts = append(parts, fmt.Sprintf("%s issues from %s and trusts %s now", name, now[i].Issuer, strings.Join(now[i].Trust, ", ")))
		}
		if j := slices.IndexFunc(recorded, func(v operation.MaterialVersion) bool { return v.Name == name }); j >= 0 {
			issuers = append(issuers, recorded[j].Issuer)
		}
	}
	message = strings.Join(parts, "; ")
	if target != "" {
		message += " (rotation " + target + ")"
	}
	message += "; the outputs were issued by " + strings.Join(issuers, ", ")
	reason = ReasonMaterialsChanged
	if o.Stale == ReasonRefreshing || o.Stale == ReasonRefreshFailed || o.Stale == ReasonNotRefreshable {
		reason = o.Stale
	}
	return metav1.ConditionTrue, reason, message, true
}

// Tracked converts a run Operation for a rotation's Outputs guard. It returns false if the
// Operation has no recorded versions, for example because its first run failed. An Operation that
// cannot be refreshed still counts: the guard waits until someone deletes it or sets finishNow.
func Tracked(namespace string, o Op) (rotation.TrackedOutput, bool) {
	if o.Spec.Run == nil || len(o.Status.Materials) == 0 {
		return rotation.TrackedOutput{}, false
	}
	t := rotation.TrackedOutput{ID: "Operation " + namespace + "/" + o.Name, Operation: o.Spec.Run.Operation,
		Materials: SDKVersions(o.Status.Materials), Refresh: "the controller runs it again"}
	if o.Stale == ReasonNotRefreshable {
		t.Refresh = "the cluster's images no longer run it; delete the Operation"
	}
	if o.Status.Expires != nil {
		t.Expires = o.Status.Expires.Time
	}
	return t, true
}

// OutputsCurrent reports whether the rotation has an Outputs guard and none of the Operations it
// lists is stale. A deleted Operation is not stale.
func OutputsCurrent(guards []v1.RotationGuard, namespace string, others []Op) bool {
	i := slices.IndexFunc(guards, func(g v1.RotationGuard) bool { return g.Kind == v1.GuardOutputs })
	if i < 0 {
		return false
	}
	for _, id := range guards[i].Outputs {
		name, ok := strings.CutPrefix(id, "Operation "+namespace+"/")
		if !ok {
			return false
		}
		if j := slices.IndexFunc(others, func(o Op) bool { return o.Name == name }); j >= 0 && others[j].Stale != "" {
			return false
		}
	}
	return true
}
