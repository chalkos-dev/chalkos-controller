package secretstore_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"

	"github.com/chalkos-dev/chalkos-controller/pkg/secretstore"
)

func newClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).Build()
}

func fleetObj(secretRef string) *v1.Fleet {
	f := &v1.Fleet{ObjectMeta: metav1.ObjectMeta{Name: "site", Namespace: "fleet-site"}}
	if secretRef != "" {
		f.Spec.Secrets = &v1.SecretsSource{SecretRef: v1.LocalRef{Name: secretRef}}
	}
	return f
}

func generate(t *testing.T) clustersecrets.Secrets {
	t.Helper()
	s, err := clustersecrets.Generate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddCluster("c", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestName(t *testing.T) {
	if got := secretstore.Name(fleetObj("")); got != "site-secrets" || !secretstore.Managed(fleetObj("")) {
		t.Errorf("Name = %s, managed %v", got, secretstore.Managed(fleetObj("")))
	}
	if got := secretstore.Name(fleetObj("kept")); got != "kept" || secretstore.Managed(fleetObj("kept")) {
		t.Errorf("Name = %s, managed %v", got, secretstore.Managed(fleetObj("kept")))
	}
}

// TestCreateAndLoad creates the managed store at store version 1, labelled with its fleet and
// owned by nothing, and reads it back.
func TestCreateAndLoad(t *testing.T) {
	c := newClient(t)
	f := fleetObj("")
	s := generate(t)
	if _, err := secretstore.Create(t.Context(), c, f, s); err != nil {
		t.Fatal(err)
	}
	var sec corev1.Secret
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "fleet-site", Name: "site-secrets"}, &sec); err != nil {
		t.Fatal(err)
	}
	if sec.Type != secretstore.Type || sec.Labels[secretstore.LabelFleet] != "site" || len(sec.OwnerReferences) != 0 {
		t.Errorf("Secret = %+v, type %s", sec.ObjectMeta, sec.Type)
	}
	st, err := secretstore.Load(t.Context(), c, f)
	if err != nil {
		t.Fatal(err)
	}
	if st.Secrets.StoreVersion != 1 || st.Secrets.OSCA.Certificate != s.OSCA.Certificate || st.Name() != "site-secrets" {
		t.Errorf("loaded store version %d, name %s", st.Secrets.StoreVersion, st.Name())
	}
	if _, err := secretstore.Create(t.Context(), c, f, s); !errors.Is(err, secretstore.ErrConflict) {
		t.Errorf("a second Create = %v, want ErrConflict", err)
	}
}

func TestLoadMissing(t *testing.T) {
	if _, err := secretstore.Load(t.Context(), newClient(t), fleetObj("")); !errors.Is(err, secretstore.ErrNotFound) {
		t.Errorf("Load = %v, want ErrNotFound", err)
	}
}

// TestLoadInvalid refuses a Secret without the key and one whose file chalkos does not read,
// with ErrInvalid and without quoting what the Secret holds.
func TestLoadInvalid(t *testing.T) {
	for name, data := range map[string]map[string][]byte{
		"holds no key secrets.json": {"other": []byte("hunter2")},
		"parse the secrets file":    {secretstore.Key: []byte("hunter2")},
	} {
		c := newClient(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kept", Namespace: "fleet-site"}, Data: data})
		_, err := secretstore.Load(t.Context(), c, fleetObj("kept"))
		if !errors.Is(err, secretstore.ErrInvalid) || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("Load = %v, want ErrInvalid: %s", err, name)
		}
	}
}

// TestSaveMovesTheVersionOn writes the store at the next store version, keeping the other keys
// of a referenced Secret, and a second writer that read the same version gets ErrConflict.
func TestSaveMovesTheVersionOn(t *testing.T) {
	s := generate(t)
	s.StoreVersion = 1
	data, err := s.Encode()
	if err != nil {
		t.Fatal(err)
	}
	c := newClient(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kept", Namespace: "fleet-site"},
		Data:       map[string][]byte{secretstore.Key: data, "other": []byte("x")},
	})
	f := fleetObj("kept")
	a, err := secretstore.Load(t.Context(), c, f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := secretstore.Load(t.Context(), c, f)
	if err != nil {
		t.Fatal(err)
	}
	next, err := a.Secrets.Clone()
	if err != nil {
		t.Fatal(err)
	}
	if err := next.AddCluster("d", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := a.Save(t.Context(), c, next); err != nil {
		t.Fatal(err)
	}
	if a.Secrets.StoreVersion != 2 {
		t.Errorf("store version %d after a save, want 2", a.Secrets.StoreVersion)
	}
	if err := b.Save(t.Context(), c, next); !errors.Is(err, secretstore.ErrConflict) {
		t.Errorf("a save over a newer store = %v, want ErrConflict", err)
	}
	if b.Secrets.StoreVersion != 1 {
		t.Errorf("store version %d after a failed save, want 1", b.Secrets.StoreVersion)
	}
	if err := b.Unchanged(t.Context(), c, f); err == nil || !strings.Contains(err.Error(), "moved on from store version 1 to 2") {
		t.Errorf("Unchanged = %v", err)
	}
	if err := a.Unchanged(t.Context(), c, f); err != nil {
		t.Errorf("Unchanged after its own save = %v", err)
	}
	var sec corev1.Secret
	if err := c.Get(t.Context(), client.ObjectKey{Namespace: "fleet-site", Name: "kept"}, &sec); err != nil {
		t.Fatal(err)
	}
	if string(sec.Data["other"]) != "x" {
		t.Errorf("the save dropped the key other: %v", sec.Data)
	}
	got, err := clustersecrets.ReadJSON(sec.Data[secretstore.Key])
	if err != nil {
		t.Fatal(err)
	}
	if got.StoreVersion != 2 || strings.Join(got.ClusterNames(), ",") != "c,d" {
		t.Errorf("saved store version %d, clusters %v", got.StoreVersion, got.ClusterNames())
	}
}

// TestLoadRefusesAManagedSecretItDidNotCreate refuses <fleet>-secrets without the controller's
// type and label: it is not the controller's to read or write.
func TestLoadRefusesAManagedSecretItDidNotCreate(t *testing.T) {
	s := generate(t)
	data, err := s.Encode()
	if err != nil {
		t.Fatal(err)
	}
	for name, meta := range map[string]struct {
		typ    corev1.SecretType
		labels map[string]string
	}{
		"no label":      {secretstore.Type, nil},
		"another fleet": {secretstore.Type, map[string]string{secretstore.LabelFleet: "other"}},
		"another type":  {corev1.SecretTypeOpaque, map[string]string{secretstore.LabelFleet: "site"}},
	} {
		c := newClient(t, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "site-secrets", Namespace: "fleet-site", Labels: meta.labels},
			Type:       meta.typ,
			Data:       map[string][]byte{secretstore.Key: data},
		})
		_, err := secretstore.Load(t.Context(), c, fleetObj(""))
		if !errors.Is(err, secretstore.ErrInvalid) || !strings.Contains(err.Error(), "the controller did not create it for the Fleet site") {
			t.Errorf("%s: Load = %v, want ErrInvalid", name, err)
		}
	}
}
