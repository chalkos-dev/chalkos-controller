package controllers_test

import (
	"fmt"
	"os"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

var prod = v1.LocalRef{Name: "prod"}

// op is an Operation of the spec in ns.
func op(ns, name string, spec v1.OperationSpec) *v1.Operation {
	return &v1.Operation{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Spec: spec}
}

// The API server refuses Operations without a cluster, of two kinds or none, that change their
// cluster or request, or that unset a rotation's finishNow.
func TestOperationRules(t *testing.T) {
	ns := namespace(t)
	for name, spec := range map[string]v1.OperationSpec{
		"no-cluster":     {Revoke: &v1.RevokeOperation{Name: "n1"}},
		"none":           {ClusterRef: prod},
		"two":            {ClusterRef: prod, Revoke: &v1.RevokeOperation{Name: "n1"}, Unrevoke: &v1.NameOperation{Name: "n1"}},
		"renew-both":     {ClusterRef: prod, Renew: &v1.RenewOperation{All: true, Nodes: []string{"n1"}}},
		"run-bad-name":   {ClusterRef: prod, Run: &v1.RunOperation{Operation: "kubeconfig"}},
		"output-nowhere": {ClusterRef: prod, Run: &v1.RunOperation{Operation: "kubernetes/kubeconfig", Outputs: map[string]v1.OperationOutput{"k": {}}}},
	} {
		if err := k8sClient.Create(t.Context(), op(ns, name, spec)); err == nil {
			t.Errorf("%s: created", name)
		}
	}
	rot := op(ns, "rot", v1.OperationSpec{ClusterRef: prod, Rotate: &v1.RotateOperation{Target: "ca"}})
	if err := k8sClient.Create(t.Context(), rot); err != nil {
		t.Fatal(err)
	}
	update(t, ns, "rot", &v1.Operation{}, func(o *v1.Operation) { o.Spec.Rotate.FinishNow = true })
	// The controller writes the status meanwhile, so each change is of the Operation as it is now.
	refused := func(name, want string, change func(*v1.Operation)) {
		t.Helper()
		eventually(t, func() error {
			var o v1.Operation
			if err := get(t, ns, name, &o); err != nil {
				return err
			}
			change(&o)
			if err := k8sClient.Update(t.Context(), &o); err == nil || !strings.Contains(err.Error(), want) {
				return fmt.Errorf("%s: %v", want, err)
			}
			return nil
		})
	}
	refused("rot", "finishNow cannot be unset once set", func(o *v1.Operation) { o.Spec.Rotate.FinishNow = false })
	refused("rot", "target cannot change", func(o *v1.Operation) { o.Spec.Rotate.Target = "node-issuer" })
	refused("rot", "clusterRef cannot change", func(o *v1.Operation) { o.Spec.ClusterRef = v1.LocalRef{Name: "edge"} })
	rev := op(ns, "rev", v1.OperationSpec{ClusterRef: prod, Revoke: &v1.RevokeOperation{Name: "n1"}})
	if err := k8sClient.Create(t.Context(), rev); err != nil {
		t.Fatal(err)
	}
	refused("rev", "request cannot change", func(o *v1.Operation) { o.Spec.Revoke.Name = "n2" })
}

// A user may create an Operation only of a kind RBAC grants them as the virtual subresource
// operations/core.<kind>, or operations/<flavor>.<operation>.
func TestPolicyChecksTheKind(t *testing.T) {
	ns := namespace(t)
	carol := userClient(t, "carol")
	grant(t, ns, "carol", "operations", "operations/core.rotate")
	rotate := op(ns, "rot", v1.OperationSpec{ClusterRef: prod, Rotate: &v1.RotateOperation{Target: "node-issuer"}})
	retire := op(ns, "ret", v1.OperationSpec{ClusterRef: prod, Revoke: &v1.RevokeOperation{Name: "w7", Retire: true}})
	eventually(t, func() error {
		err := carol.Create(t.Context(), retire.DeepCopy())
		if err == nil || !strings.Contains(err.Error(), "may not create operations/core.retire") {
			return fmt.Errorf("retire as carol: %v", err)
		}
		return nil
	})
	if err := carol.Create(t.Context(), rotate); err != nil {
		t.Fatalf("rotate as carol: %v", err)
	}
}

// A disrupt Operation needs operations/core.disrupt: core.remove, which the controller's other
// Operation of a Machine takes, does not grant it.
func TestPolicyChecksDisrupt(t *testing.T) {
	ns := namespace(t)
	dave, erin := userClient(t, "dave"), userClient(t, "erin")
	grant(t, ns, "dave", "operations", "operations/core.remove")
	grant(t, ns, "erin", "operations", "operations/core.disrupt")
	disrupt := op(ns, "w3-disrupt", v1.OperationSpec{ClusterRef: prod, Disrupt: &v1.NameOperation{Name: "w3"}})
	eventually(t, func() error {
		err := dave.Create(t.Context(), disrupt.DeepCopy())
		if err == nil || !strings.Contains(err.Error(), "may not create operations/core.disrupt") {
			return fmt.Errorf("disrupt as dave: %v", err)
		}
		return nil
	})
	if err := erin.Create(t.Context(), disrupt); err != nil {
		t.Fatalf("disrupt as erin: %v", err)
	}
}

// The ClusterRole the controller ships with grants the kinds of the Operations it creates for
// Machines, which the policy checks: remove, retire and disrupt. It grants no other kind.
func TestShippedRoleGrantsTheControllersOperations(t *testing.T) {
	ns := namespace(t)
	raw, err := os.ReadFile("../../config/rbac/role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var role rbacv1.ClusterRole
	if err := yaml.Unmarshal(raw, &role); err != nil {
		t.Fatal(err)
	}
	user := "controller-" + ns
	role.ObjectMeta = metav1.ObjectMeta{Name: user}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: user},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: user},
		Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: user}}}
	create(t, "", &role, binding)
	t.Cleanup(func() {
		_ = k8sClient.Delete(t.Context(), binding)
		_ = k8sClient.Delete(t.Context(), &role)
	})
	controller := userClient(t, user)
	for name, spec := range map[string]v1.OperationSpec{
		"w3-remove":  {ClusterRef: prod, Remove: &v1.NameOperation{Name: "w3"}},
		"w4-remove":  {ClusterRef: prod, Revoke: &v1.RevokeOperation{Name: "w4", Retire: true}},
		"w5-disrupt": {ClusterRef: prod, Disrupt: &v1.NameOperation{Name: "w5"}},
	} {
		eventually(t, func() error { return controller.Create(t.Context(), op(ns, name, spec)) })
	}
	rotate := op(ns, "rot", v1.OperationSpec{ClusterRef: prod, Rotate: &v1.RotateOperation{Target: "node-issuer"}})
	if err := controller.Create(t.Context(), rotate); err == nil || !strings.Contains(err.Error(), "may not create operations/core.rotate") {
		t.Fatalf("rotate as the controller: %v", err)
	}
}
