package controllers

import (
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets/secretstest"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"
)

// The rotation store can save after a change outside the rotation's part, such as a client lifetime
// raised by the Cluster reconciler or chalkctl. It refuses to save after a change inside that part.
func TestRotationStoreKeepsItsPart(t *testing.T) {
	s := secretstest.Cluster(t, "c", time.Now())
	data, err := s.Encode()
	if err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1.AddToScheme(scheme)
	cl := &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c", Namespace: "ns"}, Spec: v1.ClusterSpec{Secrets: &v1.SecretsSource{SecretRef: &v1.LocalRef{Name: "st"}}}}
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "st", Namespace: "ns"}, Data: map[string][]byte{secretsourcekube.StoreKey: data}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cl, sec).Build()
	rs := &rotationStore{client: c, reader: c, cluster: cl}
	other := func(change func(*clustersecrets.Secrets)) {
		st, err := secretsourcekube.LoadStore(t.Context(), c, cl)
		if err != nil {
			t.Fatal(err)
		}
		next, err := st.Secrets.Clone()
		if err != nil {
			t.Fatal(err)
		}
		change(&next)
		if err := st.Save(t.Context(), c, next); err != nil {
			t.Fatal(err)
		}
	}
	mine, version, err := rs.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := mine.BeginRotation(clustersecrets.Target{Cluster: "c", Name: clustersecrets.TargetNodeIssuer}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	other(func(s *clustersecrets.Secrets) { s.RaiseClientLifetime(720 * time.Hour) })
	if err := rs.Save(t.Context(), mine, version, rotation.TransitionBegin); err != nil {
		t.Fatalf("save over a change outside the part: %v", err)
	}
	if mine, version, err = rs.Load(t.Context()); err != nil {
		t.Fatal(err)
	} else if mine.Rotation == nil || time.Duration(mine.LongestClientLifetime) < 720*time.Hour {
		t.Fatalf("saved rotation %+v, longest client lifetime %v", mine.Rotation, mine.LongestClientLifetime)
	}
	other(func(s *clustersecrets.Secrets) {
		s.RecordPending([]clustersecrets.PendingRevocation{{Name: "w8"}}, time.Now())
	})
	if err := rs.Save(t.Context(), mine, version, rotation.TransitionNone); !errors.Is(err, rotation.ErrConflict) {
		t.Fatalf("save over a change of its part: %v", err)
	}
}
