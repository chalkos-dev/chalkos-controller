package controllers

import (
	"context"
	"errors"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
)

// staleProvision returns a fake API server with the Provision web, which has recorded the member
// web-abcde, and the Provision as it was before that.
func staleProvision(t *testing.T) (client.WithWatch, *api.Provision) {
	t.Helper()
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1.AddToScheme(s), api.AddToScheme(s)); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithStatusSubresource(&api.Provision{}).WithObjects(
		&v1.MachinePool{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "pool"}, Spec: v1.MachinePoolSpec{ClusterRef: v1.LocalRef{Name: "c"}}},
		&api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: "vm"}, Status: api.ProvisionClassStatus{
			Conditions: []metav1.Condition{{Type: v1.ConditionReady, Status: metav1.ConditionTrue}}}},
		// The class refuses these values, so a reconcile ends after it has recorded the members.
		&api.Provision{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "web", Finalizers: []string{FinalizerProvision}},
			Spec: api.ProvisionSpec{ClassRef: v1.LocalRef{Name: "vm"}, PoolRef: &v1.LocalRef{Name: "pool"}, Replicas: ptr.To[int32](1),
				Values: &apiextensionsv1.JSON{Raw: []byte(`{"chalkos":{}}`)}}}).Build()
	stale := &api.Provision{}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ns", Name: "web"}, stale); err != nil {
		t.Fatal(err)
	}
	p := stale.DeepCopy()
	p.Status.Members = []api.ProvisionMember{{Name: "web-abcde", State: api.MemberPending}}
	if err := c.Status().Update(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return c, stale
}

// keepsMember checks that web-abcde is still the only member of the Provision web.
func keepsMember(t *testing.T, c client.Client) {
	t.Helper()
	var p api.Provision
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ns", Name: "web"}, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Status.Members) != 1 || p.Status.Members[0].Name != "web-abcde" {
		t.Errorf("members %+v, want web-abcde", p.Status.Members)
	}
}

// If the cache does not have the recorded members yet, a reconcile must not pick new ones. The
// objects of the recorded members would then stay, and nothing would remove them.
func TestAStaleCacheKeepsTheMembers(t *testing.T) {
	c, stale := staleProvision(t)
	cached := interceptor.NewClient(c, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if p, ok := obj.(*api.Provision); ok {
				stale.DeepCopyInto(p)
				return nil
			}
			return c.Get(ctx, key, obj, opts...)
		}})
	r := &ProvisionReconciler{Client: cached, Reader: c, Recorder: events.NewFakeRecorder(100), refs: &refWatches{}}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(stale)}); err != nil {
		t.Fatal(err)
	}
	keepsMember(t, c)
	var p api.Provision
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(stale), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Status.Conditions) != 1 || p.Status.Conditions[0].Reason != ReasonValuesInvalid {
		t.Errorf("conditions %+v, want %s, which comes after the members", p.Status.Conditions, ReasonValuesInvalid)
	}
}

// Members computed from an outdated Provision are not written.
func TestOutdatedMembersAreNotWritten(t *testing.T) {
	c, stale := staleProvision(t)
	r := &ProvisionReconciler{Client: c, Reader: c, Recorder: events.NewFakeRecorder(100)}
	if err := r.members(t.Context(), stale); !apierrors.IsConflict(err) {
		t.Errorf("error %v, want a conflict", err)
	}
	keepsMember(t, c)
}
