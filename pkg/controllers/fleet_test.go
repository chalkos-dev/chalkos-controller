package controllers_test

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
)

// fakeClient is a fake client of the objects, with Fleet status as a subresource.
func fakeClient(t *testing.T, funcs *interceptor.Funcs, objs ...client.Object) client.WithWatch {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	b := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&v1.Fleet{})
	if funcs != nil {
		b = b.WithInterceptorFuncs(*funcs)
	}
	return b.Build()
}

// bareFleet is a Fleet f of the namespace ns without clusters or files.
func bareFleet(paused bool) *v1.Fleet {
	return &v1.Fleet{ObjectMeta: metav1.ObjectMeta{Name: "f", Namespace: "ns", Generation: 1}, Spec: v1.FleetSpec{Paused: paused}}
}

func reconcileFleet(t *testing.T, c client.Client, reader client.Reader) ctrl.Result {
	t.Helper()
	r := &controllers.FleetReconciler{Client: c, SecretReader: reader, Recorder: events.NewFakeRecorder(10), Retry: retry}
	res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "ns", Name: "f"}})
	if err != nil {
		t.Fatalf("Reconcile = %v, want no error", err)
	}
	return res
}

// TestAFleetPausedInFlightIsNotWritten creates no store when the Fleet, read again past the
// cache right before the write, is paused, though the cached copy is not.
func TestAFleetPausedInFlightIsNotWritten(t *testing.T) {
	c := fakeClient(t, nil, bareFleet(false))
	reader := fakeClient(t, nil, bareFleet(true))
	if res := reconcileFleet(t, c, reader); res.RequeueAfter == 0 {
		t.Errorf("Reconcile = %+v, want a requeue", res)
	}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ns", Name: "f-secrets"}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Errorf("Secret f-secrets: %v, want none", err)
	}
}

// TestAWriteConflictRequeues retries a store that another writer created meanwhile with a
// requeue, not an error.
func TestAWriteConflictRequeues(t *testing.T) {
	created := 0
	c := fakeClient(t, &interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		created++
		return apierrors.NewAlreadyExists(schema.GroupResource{Resource: "secrets"}, obj.GetName())
	}}, bareFleet(false))
	if res := reconcileFleet(t, c, c); res.RequeueAfter == 0 || created != 1 {
		t.Errorf("Reconcile = %+v after %d creates, want a requeue after 1", res, created)
	}
}
