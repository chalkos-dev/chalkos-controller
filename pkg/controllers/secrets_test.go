package controllers_test

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/secretstore"
)

// generated is a new secrets file of the clusters, unflavored.
func generated(t *testing.T, clusters ...string) clustersecrets.Secrets {
	t.Helper()
	s, err := clustersecrets.Generate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range clusters {
		if err := s.AddCluster(c, "", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// storeSecret is a Secret of the name that holds s as a secrets store.
func storeSecret(t *testing.T, name string, s clustersecrets.Secrets) *corev1.Secret {
	t.Helper()
	data, err := s.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name}, Data: map[string][]byte{secretstore.Key: data}}
}

// withStore is f with its secrets in the Secret of the name.
func withStore(f *v1.Fleet, name string) *v1.Fleet {
	f.Spec.Secrets = &v1.SecretsSource{SecretRef: v1.LocalRef{Name: name}}
	return f
}

// fleetCondition checks a condition of the Fleet f of ns.
func fleetCondition(t *testing.T, ns, typ string, status metav1.ConditionStatus, reason string) error {
	var f v1.Fleet
	if err := get(t, ns, "f", &f); err != nil {
		return err
	}
	c := meta.FindStatusCondition(f.Status.Conditions, typ)
	if c == nil || c.Status != status || c.Reason != reason {
		return fmt.Errorf("%s = %+v, want %s %s", typ, c, status, reason)
	}
	return nil
}

// secretsReady checks the Fleet f's SecretsReady condition.
func secretsReady(t *testing.T, ns string, status metav1.ConditionStatus, reason string) func() error {
	return func() error { return fleetCondition(t, ns, controllers.ConditionSecretsReady, status, reason) }
}

// readStore reads the secrets file of the Secret of ns.
func readStore(t *testing.T, ns, name string) (*corev1.Secret, clustersecrets.Secrets, error) {
	var s corev1.Secret
	if err := get(t, ns, name, &s); err != nil {
		return nil, clustersecrets.Secrets{}, err
	}
	secrets, err := clustersecrets.ReadJSON(s.Data[secretstore.Key])
	return &s, secrets, err
}

// managedStore checks the store the controller created for the Fleet f of ns: its clusters, its
// type and label, and that nothing owns it. It returns the store version.
func managedStore(t *testing.T, ns string, clusters ...string) (uint64, error) {
	s, secrets, err := readStore(t, ns, "f-secrets")
	if err != nil {
		return 0, err
	}
	if s.Type != secretstore.Type || s.Labels[secretstore.LabelFleet] != "f" || len(s.OwnerReferences) != 0 {
		return 0, fmt.Errorf("Secret f-secrets: %+v, type %s", s.ObjectMeta, s.Type)
	}
	if !slices.Equal(secrets.ClusterNames(), clusters) {
		return 0, fmt.Errorf("clusters %v, want %v", secrets.ClusterNames(), clusters)
	}
	return secrets.StoreVersion, nil
}

// event checks that the object of ns has an event of the reason.
func event(t *testing.T, ns, regarding, reason string) error {
	var list eventsv1.EventList
	if err := k8sClient.List(t.Context(), &list, client.InNamespace(ns)); err != nil {
		return err
	}
	for _, e := range list.Items {
		if e.Regarding.Name == regarding && e.Reason == reason {
			return nil
		}
	}
	return fmt.Errorf("no event %s of %s", reason, regarding)
}

// TestManagedSecretsStore creates <fleet>-secrets with a node CA for the fleet's cluster, though
// the image of its pool cannot be read, and adds a cluster created later.
func TestManagedSecretsStore(t *testing.T) {
	ns := namespace(t)
	f := fleetObj("f")
	// Nothing listens on port 1, so the image's declarations are not read.
	f.Spec.Images["img"] = v1.Image{Source: v1.ImageSource{OCI: "127.0.0.1:1/img:v1"}}
	create(t, ns, f, &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}}, machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil))
	var version uint64
	eventually(t, func() error {
		var err error
		if version, err = managedStore(t, ns, "c"); err != nil {
			return err
		}
		if err := event(t, ns, "f", "SecretsCreated"); err != nil {
			return err
		}
		return secretsReady(t, ns, metav1.ConditionFalse, controllers.ReasonImagesUnread)()
	})
	create(t, ns, &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "d"}})
	eventually(t, func() error {
		v, err := managedStore(t, ns, "c", "d")
		if err == nil && v <= version {
			err = fmt.Errorf("store version %d after adding a cluster, was %d", v, version)
		}
		return err
	})
	eventually(t, func() error { return event(t, ns, "f", "SecretsSynced") })
}

// image pushes an unflavored image to the registry that declares the random materials, and
// returns its reference.
func image(t *testing.T, registry, tag string, names ...string) string {
	t.Helper()
	d := materials.Declarations{APIVersion: materials.APIVersion, Materials: map[string]materials.Material{}}
	for _, n := range names {
		d.Materials[n] = materials.Material{Type: materials.Random, Bytes: 32}
	}
	data, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	h, c := ocitest.Header(), ocitest.Contract()
	c.Metadata = []byte(`{"schemaVersion": 0, "id": "chalkos", "name": "img", "platform": "metal", "rootHash": "` + h.RootHash + `", "kinds": []}`)
	c.Secrets = data
	return ocitest.Push(t, ocitest.Image(t, h, c), registry+"/img:"+tag)
}

// TestSecretsStoreFollowsTheImages generates the materials the cluster's image declares, and
// once the image declares others, generates those and marks the first orphaned, keeping them.
func TestSecretsStoreFollowsTheImages(t *testing.T) {
	registry := ocitest.Registry(t)
	ns := namespace(t)
	f := fleetObj("f")
	f.Spec.Images["img"] = v1.Image{Source: v1.ImageSource{OCI: image(t, registry, "v1", "token")}}
	create(t, ns, f, &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}}, machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil))
	var version uint64
	materialsOf := func(want map[string]bool) func() error {
		return func() error {
			_, s, err := readStore(t, ns, "f-secrets")
			if err != nil {
				return err
			}
			c := s.Clusters["c"]
			if c == nil {
				return fmt.Errorf("the store holds the clusters %v, not c", s.ClusterNames())
			}
			got := map[string]bool{}
			for name, m := range c.Materials {
				got[name] = m.Orphaned
			}
			if fmt.Sprint(got) != fmt.Sprint(want) || s.StoreVersion <= version {
				return fmt.Errorf("store version %d, materials (name: orphaned) %v; want after %d, %v", s.StoreVersion, got, version, want)
			}
			if err := secretsReady(t, ns, metav1.ConditionTrue, controllers.ReasonSecretsSynced)(); err != nil {
				return err
			}
			version = s.StoreVersion
			return nil
		}
	}
	eventually(t, materialsOf(map[string]bool{"token": false}))
	update(t, ns, "f", &v1.Fleet{}, func(f *v1.Fleet) {
		f.Spec.Images["img"] = v1.Image{Source: v1.ImageSource{OCI: image(t, registry, "v2", "other")}}
	})
	eventually(t, materialsOf(map[string]bool{"token": true, "other": false}))
	_, secrets, err := readStore(t, ns, "f-secrets")
	if err != nil {
		t.Fatal(err)
	}
	noLeak(t, ns, secrets)
}

// noLeak fails the test when a condition of the Fleet f of ns or an event of ns holds PEM or a
// secret value of the store s.
func noLeak(t *testing.T, ns string, s clustersecrets.Secrets) {
	t.Helper()
	values := [][]byte{s.RecoverySecret, []byte(s.OSCA.Key)}
	for _, c := range s.Clusters {
		values = append(values, []byte(c.NodeCA.Current.Key))
		for _, m := range c.Materials {
			values = append(values, m.Current.Value, []byte(m.Current.Key))
		}
	}
	var texts []string
	var f v1.Fleet
	if err := get(t, ns, "f", &f); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Status.Conditions {
		texts = append(texts, c.Message)
	}
	var list eventsv1.EventList
	if err := k8sClient.List(t.Context(), &list, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	for _, e := range list.Items {
		texts = append(texts, e.Note)
	}
	for _, text := range texts {
		if strings.Contains(text, "-----BEGIN") {
			t.Errorf("%q holds PEM", text)
		}
		for _, v := range values {
			if len(v) == 0 {
				continue
			}
			for _, enc := range []string{string(v), base64.StdEncoding.EncodeToString(v), hex.EncodeToString(v)} {
				if strings.Contains(text, enc) {
					t.Errorf("%q holds a secret value", text)
				}
			}
		}
	}
}

// TestReferencedSecretsStore waits for the Secret spec.secrets.secretRef names, creates none of
// its own, and adds the fleet's cluster once the Secret exists.
func TestReferencedSecretsStore(t *testing.T) {
	ns := namespace(t)
	create(t, ns, withStore(fleetObj("f"), "site-secrets"), &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}}, machineConfig("a", secretDoc("a")))
	eventually(t, secretsReady(t, ns, metav1.ConditionFalse, controllers.ReasonSecretNotFound))
	if err := get(t, ns, "f-secrets", &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Secret f-secrets: %v, want none", err)
	}
	create(t, ns, storeSecret(t, "site-secrets", generated(t)))
	eventually(t, secretsReady(t, ns, metav1.ConditionTrue, controllers.ReasonSecretsSynced))
	_, s, err := readStore(t, ns, "site-secrets")
	if err != nil {
		t.Fatal(err)
	}
	if s.StoreVersion != 1 || !slices.Equal(s.ClusterNames(), []string{"c"}) {
		t.Errorf("store version %d, clusters %v; want 1, [c]", s.StoreVersion, s.ClusterNames())
	}
}

// TestInvalidSecretsStore reports a referenced Secret without the key, and a <fleet>-secrets
// that the controller did not create, and writes neither.
func TestInvalidSecretsStore(t *testing.T) {
	for name, c := range map[string]struct {
		fleet  *v1.Fleet
		secret *corev1.Secret
	}{
		"without the key": {
			withStore(fleetObj("f"), "site-secrets"),
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "site-secrets"}, Data: map[string][]byte{"other": []byte("x")}},
		},
		"not the controller's": {fleetObj("f"), storeSecret(t, "f-secrets", generated(t))},
	} {
		t.Run(name, func(t *testing.T) {
			ns := namespace(t)
			// The Secret first: the controller creates a missing <fleet>-secrets as soon as it sees
			// the Fleet.
			create(t, ns, c.secret, c.fleet, &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}}, machineConfig("a", secretDoc("a")))
			eventually(t, secretsReady(t, ns, metav1.ConditionFalse, controllers.ReasonSecretsInvalid))
			var now corev1.Secret
			if err := get(t, ns, c.secret.Name, &now); err != nil {
				t.Fatal(err)
			}
			if now.ResourceVersion != c.secret.ResourceVersion {
				t.Errorf("Secret %s written: resource version %s, was %s", c.secret.Name, now.ResourceVersion, c.secret.ResourceVersion)
			}
		})
	}
}

// TestPausedFleet leaves a paused fleet without a store, and reads a paused fleet's store
// without changing it.
func TestPausedFleet(t *testing.T) {
	ns := namespace(t)
	f := fleetObj("f")
	f.Spec.Paused = true
	create(t, ns, f, &v1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "c"}}, machineConfig("a", secretDoc("a")))
	eventually(t, secretsReady(t, ns, metav1.ConditionFalse, controllers.ReasonPaused))
	if err := get(t, ns, "f-secrets", &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Secret f-secrets: %v, want none", err)
	}

	stored := storeSecret(t, "site-secrets", generated(t))
	create(t, ns, stored)
	update(t, ns, "f", &v1.Fleet{}, func(f *v1.Fleet) { withStore(f, "site-secrets") })
	eventually(t, secretsReady(t, ns, metav1.ConditionTrue, controllers.ReasonPaused))
	s, secrets, err := readStore(t, ns, "site-secrets")
	if err != nil {
		t.Fatal(err)
	}
	if s.ResourceVersion != stored.ResourceVersion || len(secrets.Clusters) != 0 {
		t.Errorf("the paused fleet's store changed: resource version %s, was %s; clusters %v", s.ResourceVersion, stored.ResourceVersion, secrets.ClusterNames())
	}
}
