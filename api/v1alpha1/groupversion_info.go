// Package v1alpha1 holds the fleet.chalkos.dev/v1alpha1 kinds the chalkos controller serves:
// Fleet, Cluster, MachinePool, Machine and MachineConfig. Their specs carry the fields of the
// fleet documents chalkctl reads, with the same names, plus the fields only the controller reads.
// Where chalkctl takes a file path, the controller takes a MachineConfig.
//
// +kubebuilder:object:generate=true
// +groupName=fleet.chalkos.dev
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

var (
	// GroupVersion is the group and version of the kinds.
	GroupVersion = schema.GroupVersion{Group: "fleet.chalkos.dev", Version: "v1alpha1"}

	// SchemeBuilder registers the kinds with a scheme.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the kinds to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)
