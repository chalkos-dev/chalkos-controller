package controllers

import (
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

// An Endpoint object maps to the Cluster its clusterRef names, so a load balancer's address
// reaches the cluster's nodes without waiting for a resync.
func TestClusterOfAnEndpoint(t *testing.T) {
	e := &v1.Endpoint{ObjectMeta: metav1.ObjectMeta{Name: "c-api", Namespace: "ns"},
		Spec: v1.EndpointSpec{ClusterRef: v1.LocalRef{Name: "c"}, Name: "api"}}
	want := []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: "ns", Name: "c"}}}
	if got := clusterOf(t.Context(), e); !slices.Equal(got, want) {
		t.Fatalf("clusterOf = %v, want %v", got, want)
	}
}
