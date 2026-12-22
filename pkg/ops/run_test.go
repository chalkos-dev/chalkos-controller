package ops_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/orchestration"
	"github.com/chalkos-dev/chalkos/pkg/sdk/operation"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// The mapping must cover exactly the outputs the operation declares, and a credential may only go
// to a Secret.
func TestCheckOutputs(t *testing.T) {
	op := orchestration.Operation{Steps: []orchestration.OpStep{
		{Output: &orchestration.Output{Name: "kubeconfig", Type: orchestration.OutputCredential}},
		{Output: &orchestration.Output{Name: "members", Type: orchestration.OutputTable}},
	}}
	secret := v1.OperationOutput{Secret: &v1.LocalRef{Name: "s"}}
	status := v1.OperationOutput{Status: &v1.OutputToStatus{}}
	for _, c := range []struct {
		outputs map[string]v1.OperationOutput
		err     string
	}{
		{map[string]v1.OperationOutput{"kubeconfig": secret, "members": status}, ""},
		{map[string]v1.OperationOutput{"kubeconfig": secret}, "members is not mapped"},
		{map[string]v1.OperationOutput{"kubeconfig": status, "members": status}, "kubeconfig is a credential"},
		{map[string]v1.OperationOutput{"kubeconfig": secret, "members": status, "extra": status}, "declares no output extra"},
	} {
		err := ops.CheckOutputs("kubernetes/kubeconfig", op, c.outputs)
		if (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%v: %v, want %q", c.outputs, err, c.err)
		}
	}
}

// A refresh only runs if the operation still derives from the cluster's materials and still has the
// outputs that the spec maps.
func TestRefreshable(t *testing.T) {
	op := orchestration.Operation{DerivesFrom: []string{"ca"}, Steps: []orchestration.OpStep{
		{Output: &orchestration.Output{Name: "kubeconfig", Type: orchestration.OutputCredential}}}}
	outputs := map[string]v1.OperationOutput{"kubeconfig": {Secret: &v1.LocalRef{Name: "s"}}}
	if err := ops.Refreshable("k8s/kubeconfig", op, outputs); err != nil {
		t.Fatal(err)
	}
	if err := ops.Refreshable("k8s/kubeconfig", op, nil); err == nil || !strings.Contains(err.Error(), "not mapped") {
		t.Fatalf("unmapped: %v", err)
	}
	op.DerivesFrom = nil
	if err := ops.Refreshable("k8s/kubeconfig", op, outputs); err == nil || !strings.Contains(err.Error(), "derivesFrom") {
		t.Fatalf("without derivesFrom: %v", err)
	}
}

// Versions convert between the SDK's type and the API's without loss.
func TestVersionsConvert(t *testing.T) {
	in := []operation.MaterialVersion{{Name: "ca", Issuer: "sha256:c07a9f1342be", Trust: []string{"sha256:5b1d0e2a9c41", "sha256:c07a9f1342be"}}}
	if back := ops.SDKVersions(ops.APIVersions(in)); !reflect.DeepEqual(back, in) {
		t.Fatalf("%+v", back)
	}
}

// An operation of a flavor that the cluster's images do not have is refused before anything runs. A
// refresh of it returns NotRefreshable.
func TestRunRefusesAnUnknownFlavor(t *testing.T) {
	l := newLab(t)
	job := ops.Job{Name: "op", UID: "uid-op", Spec: v1.OperationSpec{ClusterRef: v1.LocalRef{Name: "lab"},
		Run: &v1.RunOperation{Operation: "k8s/kubeconfig"}}}
	out, err := l.execute(t.Context(), job)
	var refused *ops.Refused
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "carry no flavor k8s") || out.Fence != "" {
		t.Fatalf("%+v, %v", out, err)
	}
	job.Refresh = true
	var notRefreshable *ops.NotRefreshable
	if _, err := l.execute(t.Context(), job); !errors.As(err, &notRefreshable) {
		t.Fatalf("refresh: %v", err)
	}
}
