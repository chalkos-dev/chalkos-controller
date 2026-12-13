package controllers

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

func TestRemovalOfAMachine(t *testing.T) {
	m := &v1.Machine{ObjectMeta: metav1.ObjectMeta{Name: "w3", UID: "own"}, Spec: v1.MachineSpec{ClusterRef: v1.LocalRef{Name: "c"}}}
	op := func(uid, cluster string, made bool, phase v1.OperationPhase, spec v1.OperationSpec) *v1.Operation {
		o := &v1.Operation{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{LabelMachineUID: uid}}, Spec: spec, Status: v1.OperationStatus{Phase: phase}}
		o.Spec.ClusterRef = v1.LocalRef{Name: cluster}
		if made {
			o.Labels[ops.LabelCreatedBy] = ops.CreatedBy
		}
		return o
	}
	remove := v1.OperationSpec{Remove: &v1.NameOperation{Name: "w3"}}
	retire := v1.OperationSpec{Revoke: &v1.RevokeOperation{Name: "w3", Retire: true}}
	for _, c := range []struct {
		name         string
		op           *v1.Operation
		own, earlier bool
	}{
		{"own remove", op("own", "c", true, v1.OperationSucceeded, remove), true, false},
		{"own retire", op("own", "c", true, v1.OperationRunning, retire), true, false},
		{"revoke without retire", op("own", "c", true, v1.OperationSucceeded, v1.OperationSpec{Revoke: &v1.RevokeOperation{Name: "w3"}}), false, false},
		{"remove of another name", op("own", "c", true, v1.OperationSucceeded, v1.OperationSpec{Remove: &v1.NameOperation{Name: "w4"}}), false, false},
		{"unrevoke", op("own", "c", true, v1.OperationSucceeded, v1.OperationSpec{Unrevoke: &v1.NameOperation{Name: "w3"}}), false, false},
		{"own UID, another cluster", op("own", "old", true, v1.OperationSucceeded, remove), false, false},
		{"not made by the controller", op("own", "c", false, v1.OperationSucceeded, remove), false, false},
		{"earlier, ended", op("earlier", "old", true, v1.OperationFailed, retire), false, true},
		{"earlier, waiting", op("earlier", "old", true, v1.OperationPending, remove), false, false},
		{"earlier, not made by the controller", op("earlier", "old", false, v1.OperationSucceeded, remove), false, false},
		{"earlier revoke without retire", op("earlier", "old", true, v1.OperationSucceeded, v1.OperationSpec{Revoke: &v1.RevokeOperation{Name: "w3"}}), false, false},
	} {
		if own, earlier := ownRemoval(c.op, m), earlierRemoval(c.op, m); own != c.own || earlier != c.earlier {
			t.Errorf("%s: own %v, earlier %v", c.name, own, earlier)
		}
	}
}
