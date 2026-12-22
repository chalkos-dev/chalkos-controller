package v1alpha1_test

import (
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	fleetv1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// TestAddToScheme: every kind and its list can be registered in the same scheme as chalkos's fleet
// kinds, under the same group and version.
func TestAddToScheme(t *testing.T) {
	s := runtime.NewScheme()
	if err := fleetv1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if v1alpha1.GroupVersion != fleetv1.GroupVersion {
		t.Fatalf("GroupVersion = %v, want chalkos's %v", v1alpha1.GroupVersion, fleetv1.GroupVersion)
	}
	for _, obj := range []runtime.Object{
		&v1alpha1.ProvisionClass{}, &v1alpha1.ProvisionClassList{},
		&v1alpha1.Provision{}, &v1alpha1.ProvisionList{},
	} {
		gvks, _, err := s.ObjectKinds(obj)
		if err != nil || len(gvks) != 1 || gvks[0].GroupVersion() != v1alpha1.GroupVersion {
			t.Errorf("ObjectKinds(%T) = %v, %v", obj, gvks, err)
		}
	}
}
