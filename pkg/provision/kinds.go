package provision

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

var (
	machineGK   = schema.GroupKind{Group: v1.GroupVersion.Group, Kind: "Machine"}
	endpointGK  = schema.GroupKind{Group: v1.GroupVersion.Group, Kind: "Endpoint"}
	configMapGK = schema.GroupKind{Kind: "ConfigMap"}
	secretGK    = schema.GroupKind{Kind: "Secret"}
)

// removedFirst reports whether objects of the kind are removed before any other: a Machine's
// finalizer runs its cluster's remove phase, which needs the machine's infrastructure.
func removedFirst(gk schema.GroupKind) bool { return gk == machineGK }

// recreated reports whether an object of the kind is made again once someone deleted it. A
// Machine is not: its name is retired when it goes, and Members replaces its member.
func recreated(gk schema.GroupKind) bool { return gk != machineGK }

// held says why an object that left the graph must stay, or "" when it may go. An Endpoint
// stays while its cluster exists, whose nodes' config holds it.
func held(ctx context.Context, r client.Reader, live *unstructured.Unstructured) (string, error) {
	if live.GroupVersionKind().GroupKind() != endpointGK {
		return "", nil
	}
	cluster, _, _ := unstructured.NestedString(live.Object, "spec", "clusterRef", "name")
	var c v1.Cluster
	switch err := r.Get(ctx, client.ObjectKey{Namespace: live.GetNamespace(), Name: cluster}, &c); {
	case apierrors.IsNotFound(err):
		return "", nil
	case err != nil:
		return "", err
	case c.DeletionTimestamp != nil:
		return "", nil
	}
	return fmt.Sprintf("Endpoint %s is part of Cluster %s's config; delete the Cluster first", live.GetName(), cluster), nil
}
