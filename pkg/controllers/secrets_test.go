package controllers_test

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/ociimage/ocitest"
	"github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"

	"github.com/chalkos-dev/chalkos-controller/pkg/controllers"
	"github.com/chalkos-dev/chalkos-controller/pkg/node/nodetest"
)

// storeSecret is a Secret of the name that holds s as a secrets store.
func storeSecret(t *testing.T, name string, s clustersecrets.Secrets) *corev1.Secret {
	t.Helper()
	data, err := s.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name}, Data: map[string][]byte{kube.StoreKey: data}}
}

// withStore is c with its secrets in the Secret of the name.
func withStore(c *v1.Cluster, name string) *v1.Cluster {
	c.Spec.Secrets = &v1.SecretsSource{SecretRef: &v1.LocalRef{Name: name}}
	return c
}

// clusterCondition checks a condition of the Cluster of ns.
func clusterCondition(t *testing.T, ns, name, typ string, status metav1.ConditionStatus, reason string) error {
	var c v1.Cluster
	if err := get(t, ns, name, &c); err != nil {
		return err
	}
	cd := meta.FindStatusCondition(c.Status.Conditions, typ)
	if cd == nil || cd.Status != status || cd.Reason != reason {
		return fmt.Errorf("Cluster %s: %s = %+v, want %s %s", name, typ, cd, status, reason)
	}
	return nil
}

// secretsReady checks the Cluster c's SecretsReady condition.
func secretsReady(t *testing.T, ns string, status metav1.ConditionStatus, reason string) func() error {
	return func() error { return clusterCondition(t, ns, "c", controllers.ConditionSecretsReady, status, reason) }
}

// readStore reads the secrets file of the Secret of ns.
func readStore(t *testing.T, ns, name string) (*corev1.Secret, clustersecrets.Secrets, error) {
	var s corev1.Secret
	if err := get(t, ns, name, &s); err != nil {
		return nil, clustersecrets.Secrets{}, err
	}
	secrets, err := clustersecrets.ReadJSON(s.Data[kube.StoreKey])
	return &s, secrets, err
}

// managedStore checks the store the controller created for the Cluster of ns: its cluster, its
// type and label, and that nothing owns it. It returns the secrets.
func managedStore(t *testing.T, ns, cluster string) (clustersecrets.Secrets, error) {
	s, secrets, err := readStore(t, ns, cluster+"-secrets")
	if err != nil {
		return secrets, err
	}
	if s.Type != kube.StoreType || s.Labels[v1.LabelCluster] != cluster || len(s.OwnerReferences) != 0 {
		return secrets, fmt.Errorf("Secret %s-secrets: %+v, type %s", cluster, s.ObjectMeta, s.Type)
	}
	if secrets.Cluster != cluster {
		return secrets, fmt.Errorf("the store holds the cluster %q, want %q", secrets.Cluster, cluster)
	}
	return secrets, nil
}

// trusted checks that the Cluster of ns reports the trust its secrets s record.
func trusted(t *testing.T, ns, cluster string, s clustersecrets.Secrets) error {
	var c v1.Cluster
	if err := get(t, ns, cluster, &c); err != nil {
		return err
	}
	want, err := kube.TrustStatus(s, nil)
	if err != nil {
		return err
	}
	if !equality.Semantic.DeepEqual(c.Status.Trust, want) {
		return fmt.Errorf("Cluster %s: trust %+v, want %+v", cluster, c.Status.Trust, want)
	}
	return nil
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

// eventNote checks that an Event of the reason regarding the object says note.
func eventNote(t *testing.T, ns, regarding, reason, note string) error {
	var list eventsv1.EventList
	if err := k8sClient.List(t.Context(), &list, client.InNamespace(ns)); err != nil {
		return err
	}
	var notes []string
	for _, e := range list.Items {
		if e.Regarding.Name == regarding && e.Reason == reason {
			if e.Note == note {
				return nil
			}
			notes = append(notes, e.Note)
		}
	}
	return fmt.Errorf("no event %s of %s saying %q; got %q", reason, regarding, note, notes)
}

// TestManagedSecretsStore creates <cluster>-secrets with a new cluster CA for each Cluster of the
// namespace, though the image of its pool cannot be read, and reports the trust it records.
func TestManagedSecretsStore(t *testing.T) {
	ns := namespace(t)
	c := clusterObj("c")
	// Nothing listens on port 1, so the image's declarations are not read.
	c.Spec.Images["img"] = v1.Image{Source: v1.ImageSource{OCI: "127.0.0.1:1/img:v1"}}
	create(t, ns, c, clusterObj("d"), machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")), pool("p", nil))
	eventually(t, func() error {
		for _, name := range []string{"c", "d"} {
			s, err := managedStore(t, ns, name)
			if err != nil {
				return err
			}
			if err := trusted(t, ns, name, s); err != nil {
				return err
			}
			if err := event(t, ns, name, "SecretsCreated"); err != nil {
				return err
			}
		}
		if err := secretsReady(t, ns, metav1.ConditionFalse, controllers.ReasonImagesUnread)(); err != nil {
			return err
		}
		// d has no pool, so no image says what it declares.
		return clusterCondition(t, ns, "d", controllers.ConditionSecretsReady, metav1.ConditionTrue, controllers.ReasonSecretsSynced)
	})
	_, sc, err := readStore(t, ns, "c-secrets")
	if err != nil {
		t.Fatal(err)
	}
	_, sd, err := readStore(t, ns, "d-secrets")
	if err != nil {
		t.Fatal(err)
	}
	if sc.CA.Current.Certificate == sd.CA.Current.Certificate {
		t.Error("the clusters c and d share a cluster CA")
	}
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
// once the image declares others, generates those and marks the first orphaned, keeping them. The
// image is read as the node n1 reads it, whose Registry lets the registry serve plain HTTP.
func TestSecretsStoreFollowsTheImages(t *testing.T) {
	registry := ocitest.Registry(t)
	ns := namespace(t)
	c := clusterObj("c")
	c.Spec.Images["img"] = v1.Image{Source: v1.ImageSource{OCI: image(t, registry, "v1", "token")}}
	create(t, ns, c, machineConfig("a", secretDoc("a")), machineConfig("c", secretDoc("c")+"---\n"+nodetest.InsecureRegistry(registry+"/img")),
		pool("p", map[string]v1.MachineSettings{"n1": {}}))
	var version uint64
	materialsOf := func(want map[string]bool) func() error {
		return func() error {
			s, err := managedStore(t, ns, "c")
			if err != nil {
				return err
			}
			got := map[string]bool{}
			for name, m := range s.Materials {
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
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) {
		c.Spec.Images["img"] = v1.Image{Source: v1.ImageSource{OCI: image(t, registry, "v2", "other")}}
	})
	eventually(t, materialsOf(map[string]bool{"token": true, "other": false}))
	eventually(t, func() error { return event(t, ns, "c", "SecretsSynced") })
	_, secrets, err := readStore(t, ns, "c-secrets")
	if err != nil {
		t.Fatal(err)
	}
	noLeak(t, ns, secrets)
}

// noLeak fails the test when a condition of the Cluster c of ns or an event of ns holds PEM or a
// secret value of the store s.
func noLeak(t *testing.T, ns string, s clustersecrets.Secrets) {
	t.Helper()
	values := [][]byte{s.RecoverySecret, []byte(s.CA.Current.Key), []byte(s.NodeIssuer.Current.Key)}
	for _, m := range s.Materials {
		values = append(values, m.Current.Value, []byte(m.Current.Key))
	}
	var texts []string
	var c v1.Cluster
	if err := get(t, ns, "c", &c); err != nil {
		t.Fatal(err)
	}
	for _, cd := range c.Status.Conditions {
		texts = append(texts, cd.Message)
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
// its own, and reads the cluster's trust from it once it exists.
func TestReferencedSecretsStore(t *testing.T) {
	ns := namespace(t)
	create(t, ns, withStore(clusterObj("c"), "site-secrets"), machineConfig("a", secretDoc("a")))
	eventually(t, secretsReady(t, ns, metav1.ConditionFalse, controllers.ReasonSecretNotFound))
	if err := get(t, ns, "c-secrets", &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Secret c-secrets: %v, want none", err)
	}
	secrets := nodetest.Secrets(t, "c")
	create(t, ns, storeSecret(t, "site-secrets", secrets))
	eventually(t, func() error {
		if err := secretsReady(t, ns, metav1.ConditionTrue, controllers.ReasonSecretsSynced)(); err != nil {
			return err
		}
		return trusted(t, ns, "c", secrets)
	})
}

// TestInvalidSecretsStore reports a referenced Secret without the key or of another cluster, and
// a <cluster>-secrets that the controller did not create, and writes none of them.
func TestInvalidSecretsStore(t *testing.T) {
	for name, c := range map[string]struct {
		cluster *v1.Cluster
		secret  *corev1.Secret
	}{
		"without the key": {
			withStore(clusterObj("c"), "site-secrets"),
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "site-secrets"}, Data: map[string][]byte{"other": []byte("x")}},
		},
		"of another cluster":   {withStore(clusterObj("c"), "site-secrets"), storeSecret(t, "site-secrets", nodetest.Secrets(t, "d"))},
		"not the controller's": {clusterObj("c"), storeSecret(t, "c-secrets", nodetest.Secrets(t, "c"))},
	} {
		t.Run(name, func(t *testing.T) {
			ns := namespace(t)
			// The Secret first: the controller creates a missing <cluster>-secrets as soon as it
			// sees the Cluster.
			create(t, ns, c.secret, c.cluster, machineConfig("a", secretDoc("a")))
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

// TestPausedCluster leaves a paused cluster without a store, and reads a paused cluster's store
// without changing it.
func TestPausedCluster(t *testing.T) {
	ns := namespace(t)
	c := clusterObj("c")
	c.Spec.Paused = true
	create(t, ns, c, machineConfig("a", secretDoc("a")))
	eventually(t, secretsReady(t, ns, metav1.ConditionFalse, controllers.ReasonPaused))
	if err := get(t, ns, "c-secrets", &corev1.Secret{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Secret c-secrets: %v, want none", err)
	}

	secrets := nodetest.Secrets(t, "c")
	stored := storeSecret(t, "site-secrets", secrets)
	create(t, ns, stored)
	update(t, ns, "c", &v1.Cluster{}, func(c *v1.Cluster) { withStore(c, "site-secrets") })
	eventually(t, func() error {
		if err := secretsReady(t, ns, metav1.ConditionTrue, controllers.ReasonPaused)(); err != nil {
			return err
		}
		return trusted(t, ns, "c", secrets)
	})
	s, _, err := readStore(t, ns, "site-secrets")
	if err != nil {
		t.Fatal(err)
	}
	if s.ResourceVersion != stored.ResourceVersion {
		t.Errorf("the paused cluster's store changed: resource version %s, was %s", s.ResourceVersion, stored.ResourceVersion)
	}
}
