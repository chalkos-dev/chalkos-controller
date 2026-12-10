package controllers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	chalkclient "github.com/chalkos-dev/chalkos/pkg/client"
	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	sdkflavor "github.com/chalkos-dev/chalkos/pkg/sdk/flavor"
	"github.com/chalkos-dev/chalkos/pkg/sdk/rotation"
	"github.com/chalkos-dev/chalkos/pkg/sdk/runsetup"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"

	"github.com/chalkos-dev/chalkos-controller/pkg/node"
	"github.com/chalkos-dev/chalkos-controller/pkg/ops"
)

// clusterEnv is a cluster as a job reaches it: built from its objects, its store, and its nodes at
// their Machines' addresses, reached with admin certificates of the store's cluster CA.
type clusterEnv struct {
	fc    *fleet.Cluster
	dc    *deliver.Cluster
	store *secretsourcekube.Store
	nodes runsetup.Nodes
	dial  func(ctx context.Context, name string) (*chalkclient.Conn, error)
	// redact removes the values of the cluster's Secret documents from a line.
	redact func(string) string
}

// loadCluster builds c from its objects and reads its store. It refuses images not pinned to a
// digest and a cluster that does not build. On an error, the env's redact is the one to pass the
// error's message through.
func loadCluster(ctx context.Context, cl client.Client, r client.Reader, c *v1.Cluster) (*clusterEnv, error) {
	none := &clusterEnv{redact: func(s string) string { return s }}
	objs, err := kube.List(ctx, cl, c.Namespace, c.Name)
	if err != nil {
		return none, err
	}
	// The Cluster as read past the cache, with the images it pins now.
	objs.Cluster = *c
	if unpinned := pinned(&objs); len(unpinned) > 0 {
		return none, fmt.Errorf("the images %s are pinned to no digest", strings.Join(unpinned, ", "))
	}
	fc, err := objs.Build(ctx, fleet.Options{Registry: registryReader(ctx, r, c)})
	if err != nil {
		return none, fmt.Errorf("the cluster's objects do not build it: %w", err)
	}
	dc := deliver.NewCluster(fc, nil, secretsourcekube.New(ctx, r, c.Namespace))
	ce := &clusterEnv{fc: fc, dc: dc, redact: redactor(dc)}
	if ce.store, err = secretsourcekube.LoadStore(ctx, r, c); err != nil {
		return ce, err
	}
	certs := &adminCerts{secrets: ce.store.Secrets}
	ce.dial = func(ctx context.Context, name string) (*chalkclient.Conn, error) {
		addr, err := ce.address(name)
		if err != nil {
			return nil, err
		}
		cert, err := certs.get()
		if err != nil {
			return nil, err
		}
		conn, _, err := sdk.DialInstalled(ctx, addr, ce.store.Secrets, name, cert)
		return conn, err
	}
	ce.nodes = runsetup.Nodes{Of: dc, Check: dc.Node, Dial: ce.dial}
	return ce, nil
}

// address is where the node's chalkd answers.
func (ce *clusterEnv) address(name string) (string, error) {
	p := ce.fc.Pool(name)
	if p == nil || p.Spec.Machines[name].Address == "" {
		return "", fmt.Errorf("%s has no address", name)
	}
	return p.Spec.Machines[name].Address, nil
}

// call is the rotation driver's call of a node: dialled with the secrets s the driver passes and
// an admin certificate of their cluster CA, as a rotation of the cluster CA changes them as it
// goes. Its error names the node.
func (ce *clusterEnv) call(ctx context.Context, s clustersecrets.Secrets, n rotation.Node, fn func(*chalkclient.Conn) error) error {
	addr, err := ce.address(n.Name)
	if err != nil {
		return err
	}
	cert, err := sdk.AdminCertificate(s, node.ClientName, time.Now())
	if err != nil {
		return err
	}
	conn, _, err := sdk.DialInstalled(ctx, addr, s, n.Name, cert)
	if err != nil {
		return sdkflavor.Named(n.Name, err)
	}
	defer conn.Close()
	return sdkflavor.Named(n.Name, fn(conn))
}

// storeConflict reports whether err is another writer's change of the store since it was read.
func storeConflict(err error) bool { return errors.Is(err, secretsourcekube.ErrStoreConflict) }

// updateStore reads c's store again, has change change it and saves it, again after another
// writer's conflict, and returns what it wrote, or what it read when change reported no change.
func updateStore(ctx context.Context, cl client.Client, r client.Reader, c *v1.Cluster, change func(*clustersecrets.Secrets) (bool, error)) (clustersecrets.Secrets, error) {
	var out clustersecrets.Secrets
	err := retry.OnError(retry.DefaultRetry, storeConflict, func() error {
		st, err := secretsourcekube.LoadStore(ctx, r, c)
		if err != nil {
			return err
		}
		next, err := st.Secrets.Clone()
		if err != nil {
			return err
		}
		changed, err := change(&next)
		if err != nil || !changed {
			out = st.Secrets
			return err
		}
		if err := st.Save(ctx, cl, next); err != nil {
			return err
		}
		out = st.Secrets
		return nil
	})
	return out, err
}

// rotationStore is c's store as a rotation.Store. As chalkctl's secrets file store, its version is
// clustersecrets.Part, the digest of what runs own, so a write outside it, as a client lifetime
// raised, saves between the rotation's Steps without a conflict; Save merges the rotation's part
// into the store as it is then. Failures to reach the store wrap ops.ErrUnavailable.
type rotationStore struct {
	client  client.Client
	reader  client.Reader
	cluster *v1.Cluster
	// read is the store version of the copy the rotation last loaded.
	read uint64
}

var _ rotation.Store = (*rotationStore)(nil)

func (s *rotationStore) Load(ctx context.Context) (clustersecrets.Secrets, string, error) {
	st, err := secretsourcekube.LoadStore(ctx, s.reader, s.cluster)
	if err != nil {
		return clustersecrets.Secrets{}, "", fmt.Errorf("%w: %w", ops.ErrUnavailable, err)
	}
	s.read = st.Secrets.StoreVersion
	c, err := st.Secrets.Clone()
	return c, clustersecrets.Part(st.Secrets), err
}

func (s *rotationStore) Save(ctx context.Context, next clustersecrets.Secrets, version string, _ rotation.Transition) error {
	err := retry.OnError(retry.DefaultRetry, storeConflict, func() error {
		st, err := secretsourcekube.LoadStore(ctx, s.reader, s.cluster)
		if err != nil {
			return fmt.Errorf("%w: %w", ops.ErrUnavailable, err)
		}
		merged, err := clustersecrets.Merge(st.Secrets, next, version, s.read)
		if pe, ok := errors.AsType[*clustersecrets.PartChangedError](err); ok {
			return fmt.Errorf("the secrets store %s changed in the rotation's part since it was read (store version %d → %d): %w", st.Name(), pe.Read, pe.Have, rotation.ErrConflict)
		}
		if err != nil {
			return err
		}
		if err := st.Save(ctx, s.client, merged); err != nil {
			if storeConflict(err) {
				return err
			}
			return fmt.Errorf("%w: %w", ops.ErrUnavailable, err)
		}
		s.read = st.Secrets.StoreVersion
		return nil
	})
	if storeConflict(err) {
		// Other writers kept the Secret busy: the driver loads again at its next Step.
		return fmt.Errorf("%w: %w", rotation.ErrConflict, err)
	}
	return err
}
