// The comments // --8<-- mark the section the docs include.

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

// clusterEnv gives a job access to a cluster: the cluster built from its objects, its secrets
// store, and its nodes at the addresses in their Machines, using admin certificates of the store's
// cluster CA.
type clusterEnv struct {
	fc    *fleet.Cluster
	dc    *deliver.Cluster
	store *secretsourcekube.Store
	nodes runsetup.Nodes
	dial  func(ctx context.Context, name string) (*chalkclient.Conn, error)
	// redact removes the values of the cluster's Secret documents from a line.
	redact func(string) string
}

// loadCluster builds c from its objects and reads its store. It returns an error if an image is not
// pinned to a digest or the cluster cannot be built. Even then, the returned env has a redact
// function, and the error's message must be passed through it.
func loadCluster(ctx context.Context, cl client.Client, r client.Reader, c *v1.Cluster) (*clusterEnv, error) {
	none := &clusterEnv{redact: func(s string) string { return s }}
	// --8<-- [start:build]
	objs, err := kube.List(ctx, cl, c.Namespace, c.Name)
	if err != nil {
		return none, err
	}
	// c was read past the cache, so it has the current pins.
	objs.Cluster = *c
	if unpinned := pinned(&objs); len(unpinned) > 0 {
		return none, fmt.Errorf("the images %s are pinned to no digest", strings.Join(unpinned, ", "))
	}
	fc, err := objs.Build(ctx, fleet.Options{Registry: registryReader(ctx, r, c)})
	if err != nil {
		return none, fmt.Errorf("the cluster's objects do not build it: %w", err)
	}
	dc := deliver.NewCluster(fc, nil, secretsourcekube.New(ctx, r, c.Namespace))
	// --8<-- [end:build]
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

// address returns the address of the node's chalkd.
func (ce *clusterEnv) address(name string) (string, error) {
	p := ce.fc.Pool(name)
	if p == nil || p.Spec.Machines[name].Address == "" {
		return "", fmt.Errorf("%s has no address", name)
	}
	return p.Spec.Machines[name].Address, nil
}

// call connects to a node for the rotation driver. It uses the secrets s from the driver and an
// admin certificate of their cluster CA, because a rotation of the cluster CA changes them as it
// proceeds. Errors include the node's name.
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

// storeConflict reports whether err means that someone else changed the store since it was read.
func storeConflict(err error) bool { return errors.Is(err, secretsourcekube.ErrStoreConflict) }

// updateStore reads c's store, applies change and saves the result, and retries after a conflict
// with another writer. It returns the secrets it wrote, or those it read if change reported that
// nothing changed.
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

// rotationStore implements rotation.Store for c's store. Like for chalkctl's secrets file, the
// version is clustersecrets.Part, a digest of only the part that runs own. Other writers can
// therefore change the rest between the rotation's Steps, for example to raise a client lifetime,
// without causing a conflict. Save merges the rotation's part into the current store.
//
// Errors from reaching the store wrap ops.ErrUnavailable.
type rotationStore struct {
	client  client.Client
	reader  client.Reader
	cluster *v1.Cluster
	// read is the version of the store that the rotation last loaded.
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
		// Other writers kept changing the Secret. The driver loads it again at its next Step.
		return fmt.Errorf("%w: %w", rotation.ErrConflict, err)
	}
	return err
}
