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

// Every output the operation declares is mapped, none that it does not declare, and a credential
// goes to a Secret alone.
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

// A refresh runs only an operation that still derives from the cluster's materials and whose
// outputs are still mapped as the spec maps them.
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

// Versions convert between the SDK's and the API's without loss.
func TestVersionsConvert(t *testing.T) {
	in := []operation.MaterialVersion{{Name: "ca", Issuer: "sha256:c07a9f1342be", Trust: []string{"sha256:5b1d0e2a9c41", "sha256:c07a9f1342be"}}}
	if back := ops.SDKVersions(ops.APIVersions(in)); !reflect.DeepEqual(back, in) {
		t.Fatalf("%+v", back)
	}
}

// An operation of a flavor the cluster's images do not carry is refused before anything runs; a
// refresh of it is not refreshable.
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
