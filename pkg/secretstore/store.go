// Package secretstore keeps a fleet's secrets in a Kubernetes Secret of its namespace, the
// secrets store: the plaintext secrets file, as chalkctl's secrets.json holds it, under the key
// secrets.json. Fleet.spec.secrets.secretRef names the Secret; without it the controller creates
// one named <fleet>-secrets. Every write moves the file's store version on and fails with
// ErrConflict when the Secret changed since it was read.
//
// Errors name the Secret and what is wrong with it, never a value it holds.
package secretstore

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
)

const (
	// Key is the key of the Secret that holds the secrets file.
	Key = "secrets.json"
	// Type is the type of the Secret the controller creates.
	Type corev1.SecretType = "fleet.chalkos.dev/secrets"
	// LabelFleet is the label of the Secret the controller creates: the name of its Fleet.
	LabelFleet = "fleet.chalkos.dev/fleet"
)

var (
	// ErrNotFound is Load's error for a Secret that does not exist.
	ErrNotFound = errors.New("the secrets store does not exist")
	// ErrInvalid is Load's error for a Secret without the key, whose secrets file chalkos does not
	// read, or, for a managed store, that the controller did not create for the fleet.
	ErrInvalid = errors.New("the secrets store holds no secrets file chalkos reads")
	// ErrConflict is the error of a write over a Secret that changed since it was read, or of a
	// Create of a Secret that exists.
	ErrConflict = errors.New("the secrets store changed since it was read")
)

// Managed reports whether the controller creates f's store: f names none.
func Managed(f *v1.Fleet) bool { return f.Spec.Secrets == nil }

// Name is the name of the Secret of f's store: the one spec.secrets.secretRef names, else
// <fleet>-secrets.
func Name(f *v1.Fleet) string {
	if f.Spec.Secrets != nil {
		return f.Spec.Secrets.SecretRef.Name
	}
	return f.Name + "-secrets"
}

// Store is a store as it was read: the secrets and the Secret that holds them.
type Store struct {
	Secrets clustersecrets.Secrets
	secret  *corev1.Secret
}

// Name is the name of the store's Secret.
func (st *Store) Name() string { return st.secret.Name }

// Load reads f's store through r, which reads past any cache, such as a manager's API reader.
// Other errors than ErrNotFound and ErrInvalid are the API server's.
func Load(ctx context.Context, r client.Reader, f *v1.Fleet) (*Store, error) {
	key := client.ObjectKey{Namespace: f.Namespace, Name: Name(f)}
	var sec corev1.Secret
	switch err := r.Get(ctx, key, &sec); {
	case apierrors.IsNotFound(err):
		return nil, fmt.Errorf("Secret %s/%s: %w", key.Namespace, key.Name, ErrNotFound)
	case err != nil:
		return nil, fmt.Errorf("read the secrets store %s/%s: %w", key.Namespace, key.Name, err)
	}
	// A managed store is the controller's alone: a Secret of the name that someone else wrote is
	// neither read nor written over.
	if Managed(f) && (sec.Type != Type || sec.Labels[LabelFleet] != f.Name) {
		return nil, fmt.Errorf("the Secret %s/%s is not of the type %s with the label %s=%s: the controller did not create it for the Fleet %s: %w",
			key.Namespace, key.Name, Type, LabelFleet, f.Name, f.Name, ErrInvalid)
	}
	data, ok := sec.Data[Key]
	if !ok {
		return nil, fmt.Errorf("the Secret %s/%s holds no key %s: %w", key.Namespace, key.Name, Key, ErrInvalid)
	}
	s, err := clustersecrets.ReadJSON(data)
	if err != nil {
		return nil, fmt.Errorf("the Secret %s/%s: %w: %w", key.Namespace, key.Name, ErrInvalid, err)
	}
	return &Store{Secrets: s, secret: &sec}, nil
}

// Create creates f's managed store with s at store version 1, the file's first write. Nothing
// owns the Secret: deleting the Fleet keeps the OS CA its installed nodes trust. A Secret of the
// name that exists already is ErrConflict.
func Create(ctx context.Context, c client.Client, f *v1.Fleet, s clustersecrets.Secrets) (*Store, error) {
	s.StoreVersion = 1
	data, err := s.Encode()
	if err != nil {
		return nil, err
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: Name(f), Namespace: f.Namespace, Labels: map[string]string{LabelFleet: f.Name}},
		Type:       Type,
		Data:       map[string][]byte{Key: data},
	}
	switch err := c.Create(ctx, sec); {
	case apierrors.IsAlreadyExists(err):
		return nil, fmt.Errorf("create the secrets store %s/%s: %w", sec.Namespace, sec.Name, ErrConflict)
	case err != nil:
		return nil, fmt.Errorf("create the secrets store %s/%s: %w", sec.Namespace, sec.Name, err)
	}
	return &Store{Secrets: s, secret: sec}, nil
}

// Save writes next in place of the store's secrets at the next store version, unless the Secret
// changed since it was read: then the error wraps ErrConflict and st stays as it was. The
// Secret's other keys stay as they are.
func (st *Store) Save(ctx context.Context, c client.Client, next clustersecrets.Secrets) error {
	next.StoreVersion = st.Secrets.StoreVersion + 1
	data, err := next.Encode()
	if err != nil {
		return err
	}
	sec := st.secret.DeepCopy()
	sec.Data[Key] = data
	switch err := c.Update(ctx, sec); {
	case apierrors.IsConflict(err):
		return fmt.Errorf("save the secrets store %s/%s: %w", sec.Namespace, sec.Name, ErrConflict)
	case err != nil:
		return fmt.Errorf("save the secrets store %s/%s: %w", sec.Namespace, sec.Name, err)
	}
	st.Secrets, st.secret = next, sec
	return nil
}

// Unchanged reads f's store again through r and refuses when its store version moved on since
// st was read, as a sync or a rotation moves it: material cut from st would be from before.
func (st *Store) Unchanged(ctx context.Context, r client.Reader, f *v1.Fleet) error {
	now, err := Load(ctx, r, f)
	if err != nil {
		return err
	}
	if now.Secrets.StoreVersion != st.Secrets.StoreVersion {
		return fmt.Errorf("the secrets store %s moved on from store version %d to %d", st.Name(), st.Secrets.StoreVersion, now.Secrets.StoreVersion)
	}
	return nil
}
