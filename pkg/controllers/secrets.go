// The comments // --8<-- mark the section the docs include.

package controllers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/materials"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"
	secretsourcekube "github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube"
)

// The condition of a Cluster's secrets store and its reasons.
const (
	// ConditionSecretsReady tells whether the cluster's secrets store has the materials that its
	// images declare.
	ConditionSecretsReady = "SecretsReady"
	// ReasonSecretsSynced: the store has the materials that the cluster's images declare.
	ReasonSecretsSynced = "Synced"
	// ReasonImagesUnread: an image of the cluster could not be read, so the materials it declares
	// are missing from the store. The cluster CA and the node issuer are there.
	ReasonImagesUnread = "ImagesUnread"
	// ReasonSecretNotFound: the Secret in spec.secrets.secretRef does not exist.
	ReasonSecretNotFound = "SecretNotFound"
	// ReasonSecretsInvalid: the store's Secret does not contain a secrets file that belongs to this
	// cluster and that this version of chalkos can read.
	ReasonSecretsInvalid = "SecretsInvalid"
	// ReasonSyncFailed: the store cannot be synced with the materials that the cluster's images
	// declare.
	ReasonSyncFailed = "SyncFailed"
	// ReasonPaused: the cluster is paused, so the controller changes nothing.
	ReasonPaused = "Paused"
)

// errRetry means that the store or the Cluster changed while secrets ran: there was a write
// conflict, or the Cluster was paused or changed since the reconcile read it.
var errRetry = errors.New("the secrets store or the Cluster changed meanwhile")

// stored is the result of ClusterReconciler.secrets: the SecretsReady condition, and the secrets
// and declarations for the trust status. These are nil if the store was not read.
type stored struct {
	cond         metav1.Condition
	secrets      *clustersecrets.Secrets
	declarations *materials.Declarations
	// unread is set if the store or an image could not be read. The reconciler then tries again
	// after Retry.
	unread bool
}

// secrets syncs c's secrets store with the materials that its images declare, like chalkctl secrets
// sync. If c has no spec.secrets, it creates the store <cluster>-secrets. fc is the built cluster,
// or nil if it could not be built. In that case, and for a paused cluster, the store is only read.
//
// Errors other than errRetry come from the API server.
func (r *ClusterReconciler) secrets(ctx context.Context, c *v1.Cluster, fc *fleet.Cluster) (stored, error) {
	out := func(status metav1.ConditionStatus, reason, msg string) stored {
		return stored{cond: metav1.Condition{Type: ConditionSecretsReady, Status: status, Reason: reason, Message: msg}}
	}
	// The declarations of the cluster's images are also needed for the trust status.
	var d *materials.Declarations
	var unread *deliver.Unread
	var declared error
	if fc != nil {
		d, unread, declared = deliver.ClusterDeclarations(fc, true)
	}
	name := secretsourcekube.StoreName(c)
	store, err := secretsourcekube.LoadStore(ctx, r.SecretReader, c)
	missing := errors.Is(err, secretsourcekube.ErrStoreNotFound)
	switch {
	case missing && !secretsourcekube.Managed(c):
		o := out(metav1.ConditionFalse, ReasonSecretNotFound, fmt.Sprintf("the Secret %s that spec.secrets.secretRef names does not exist", name))
		o.unread = true
		return o, nil
	case missing && c.Spec.Paused:
		return out(metav1.ConditionFalse, ReasonPaused, fmt.Sprintf("the cluster is paused, so the controller does not create its secrets store %s", name)), nil
	case missing && fc == nil:
		return out(metav1.ConditionUnknown, ReasonBuildFailed, fmt.Sprintf("the cluster's objects do not build, so the controller does not create its secrets store %s", name)), nil
	case errors.Is(err, secretsourcekube.ErrStoreInvalid):
		o := out(metav1.ConditionFalse, ReasonSecretsInvalid, err.Error())
		o.unread = true
		return o, nil
	case err != nil && !missing:
		return stored{}, err
	case c.Spec.Paused:
		o := out(metav1.ConditionTrue, ReasonPaused, fmt.Sprintf("the cluster is paused, so the controller reads its secrets store %s and does not change it", name))
		o.secrets, o.declarations = &store.Secrets, d
		return o, nil
	case fc == nil:
		o := out(metav1.ConditionUnknown, ReasonBuildFailed, fmt.Sprintf("the cluster's objects do not build, so the controller reads its secrets store %s and does not sync it", name))
		o.secrets = &store.Secrets
		return o, nil
	}
	now := time.Now()
	var next clustersecrets.Secrets
	if missing {
		// Generate the secrets of a new cluster like chalkctl gen secrets.
		if next, err = clustersecrets.Generate(c.Name, c.Spec.Flavor, now); err != nil {
			return stored{}, err
		}
	} else if next, err = store.Secrets.Clone(); err != nil {
		return stored{}, err
	}
	failed := func(err error) stored {
		o := out(metav1.ConditionFalse, ReasonSyncFailed, err.Error())
		if !missing {
			o.secrets = &store.Secrets
		}
		return o
	}
	if declared != nil {
		return failed(declared), nil
	}
	changes, err := next.Sync(d, now)
	if err != nil {
		return failed(err), nil
	}
	if missing || clustersecrets.AnyChanged(changes) {
		if err := r.unchanged(ctx, c); err != nil {
			return stored{}, err
		}
	}
	switch {
	case missing:
		if _, err := secretsourcekube.CreateStore(ctx, r.Client, c, next); errors.Is(err, secretsourcekube.ErrStoreConflict) {
			return stored{}, errRetry
		} else if err != nil {
			return stored{}, err
		}
		r.Recorder.Eventf(c, nil, corev1.EventTypeNormal, "SecretsCreated", "CreateSecrets",
			"created the secrets store %s with a new cluster CA", name)
	case clustersecrets.AnyChanged(changes):
		if err := store.Save(ctx, r.Client, next); errors.Is(err, secretsourcekube.ErrStoreConflict) {
			return stored{}, errRetry
		} else if err != nil {
			return stored{}, err
		}
		next = store.Secrets
		r.Recorder.Eventf(c, nil, corev1.EventTypeNormal, "SecretsSynced", "SyncSecrets", "synced the secrets store %s: %s", name, summary(changes))
	}
	o := out(metav1.ConditionTrue, ReasonSecretsSynced, fmt.Sprintf("the secrets store %s holds the materials the cluster's images declare", name))
	if unread != nil {
		o = out(metav1.ConditionFalse, ReasonImagesUnread, unreadNote(*unread))
		o.unread = true
	}
	o.secrets, o.declarations = &next, d
	return o, nil
}

// --8<-- [start:unchanged]

// unchanged checks that c has not changed since the reconcile read it, right before its store is
// written. It reads c past the cache and returns errRetry if c is gone, paused or changed. This
// way, a cluster that was paused while its reconcile waited in the queue keeps its store as it is.
func (r *ClusterReconciler) unchanged(ctx context.Context, c *v1.Cluster) error {
	var now v1.Cluster
	switch err := r.SecretReader.Get(ctx, client.ObjectKeyFromObject(c), &now); {
	case apierrors.IsNotFound(err):
		return errRetry
	case err != nil:
		return err
	case now.Spec.Paused || now.Generation != c.Generation:
		return errRetry
	}
	return nil
}

// --8<-- [end:unchanged]

// unreadNote says which image of the cluster could not be read and why.
func unreadNote(u deliver.Unread) string {
	if u.Err != nil {
		return fmt.Sprintf("the image %s cannot be read: %v", u.Image, u.Err)
	}
	return fmt.Sprintf("the image %s is not built yet", u.Image)
}

// summary lists the materials that a sync changed and what happened to each. It never includes
// values.
func summary(changes []clustersecrets.Change) string {
	var out []string
	for _, c := range changes {
		if c.Changed() {
			out = append(out, c.Material+" "+c.What)
		}
	}
	return strings.Join(out, ", ")
}

// resolved removes AnnotationResolveImages from c after its images have been resolved again, and
// records the pinned digests in an event.
func (r *ClusterReconciler) resolved(ctx context.Context, c *v1.Cluster) error {
	var pins []string
	for _, n := range slices.Sorted(maps.Keys(c.Status.Images)) {
		pins = append(pins, n+" "+short(c.Status.Images[n].Digest))
	}
	r.Recorder.Eventf(c, nil, corev1.EventTypeNormal, "ImagesResolved", "PinImages", "resolved the images again: %s", strings.Join(pins, ", "))
	before := c.DeepCopy()
	delete(c.Annotations, AnnotationResolveImages)
	return r.Client.Patch(ctx, c, client.MergeFrom(before))
}
