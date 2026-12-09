// Package v1alpha1 holds the fleet.chalkos.dev/v1alpha1 kinds that only the chalkos controller
// reads: ProvisionClass and Provision. The kinds a cluster's config is built from, such as
// Cluster, Machine and Endpoint, are in github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1, which
// chalkctl reads too; a manager's scheme registers both packages.
//
// +kubebuilder:object:generate=true
// +groupName=fleet.chalkos.dev
package v1alpha1

// The deepcopy methods in zz_generated.deepcopy.go, the CRDs and the API reference are generated
// from this package by nix run .#generate.

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	// GroupVersion is the group and version of the kinds, the same as chalkos's fleet kinds.
	GroupVersion = schema.GroupVersion{Group: "fleet.chalkos.dev", Version: "v1alpha1"}

	// SchemeBuilder registers the kinds with a scheme.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)

	// AddToScheme adds the kinds to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

// addKnownTypes adds the kinds and their lists to s.
func addKnownTypes(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion,
		&ProvisionClass{}, &ProvisionClassList{},
		&Provision{}, &ProvisionList{},
	)
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}
