package controllers_test

import (
	"context"
	"net/http"
	"strings"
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
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
)

// fakeClient returns a fake client with the objects. The status of Clusters and MachinePools is a
// subresource.
func fakeClient(t *testing.T, funcs *interceptor.Funcs, objs ...client.Object) client.WithWatch {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := api.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	b := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithStatusSubresource(&v1.Cluster{}, &v1.MachinePool{})
	if funcs != nil {
		b = b.WithInterceptorFuncs(*funcs)
	}
	return b.Build()
}

// bareCluster returns the Cluster c in the namespace ns, without images, pools or files.
func bareCluster(paused bool) *v1.Cluster {
	return &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns", Generation: 1}, Spec: v1.ClusterSpec{Paused: paused}}
}

func reconcileCluster(t *testing.T, c client.Client, reader client.Reader) ctrl.Result {
	t.Helper()
	r := &controllers.ClusterReconciler{Client: c, SecretReader: reader, Recorder: events.NewFakeRecorder(10), Retry: retry}
	res, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "ns", Name: "c"}})
	if err != nil {
		t.Fatalf("Reconcile = %v, want no error", err)
	}
	return res
}

// TestAClusterPausedInFlightIsNotWritten: the cached Cluster is not paused, but the current one is.
// The controller must notice when it reads the Cluster again right before the write, and create no
// store.
func TestAClusterPausedInFlightIsNotWritten(t *testing.T) {
	c := fakeClient(t, nil, bareCluster(false))
	reader := fakeClient(t, nil, bareCluster(true))
	if res := reconcileCluster(t, c, reader); res.RequeueAfter == 0 {
		t.Errorf("Reconcile = %+v, want a requeue", res)
	}
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "ns", Name: "c-secrets"}, &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Errorf("Secret c-secrets: %v, want none", err)
	}
}

// TestAWriteConflictRequeues: if another writer has created the store in the meantime, the
// reconcile is requeued and does not return an error.
func TestAWriteConflictRequeues(t *testing.T) {
	created := 0
	c := fakeClient(t, &interceptor.Funcs{Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
		created++
		return apierrors.NewAlreadyExists(schema.GroupResource{Resource: "secrets"}, obj.GetName())
	}}, bareCluster(false))
	if res := reconcileCluster(t, c, c); res.RequeueAfter == 0 || created != 1 {
		t.Errorf("Reconcile = %+v after %d creates, want a requeue after 1", res, created)
	}
}

// TestAResolveWaitsForEveryImage: while an image cannot be read, the annotation that asks to
// resolve the images stays, and no event says that they were resolved.
func TestAResolveWaitsForEveryImage(t *testing.T) {
	down := ocitest.RegistryWith(t, func(w http.ResponseWriter, _ *http.Request) bool {
		w.WriteHeader(http.StatusInternalServerError)
		return true
	})
	cl := bareCluster(false)
	cl.Annotations = map[string]string{controllers.AnnotationResolveImages: "now"}
	cl.Spec.Images = map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: down + "/img:v1"}}}
	c := fakeClient(t, nil, cl)
	rec := events.NewFakeRecorder(10)
	r := &controllers.ClusterReconciler{Client: c, SecretReader: c, Recorder: rec, Retry: retry}
	if _, err := r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cl)}); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(t.Context(), client.ObjectKeyFromObject(cl), cl); err != nil {
		t.Fatal(err)
	}
	if _, ok := cl.Annotations[controllers.AnnotationResolveImages]; !ok {
		t.Error("the annotation is gone, though the image was not read")
	}
	close(rec.Events)
	for e := range rec.Events {
		if strings.Contains(e, "ImagesResolved") {
			t.Errorf("event %q", e)
		}
	}
}
