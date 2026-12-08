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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/clustersecrets"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/sdk/deliver"

	"github.com/chalkos-dev/chalkos-controller/pkg/secretstore"
)

// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=fleets,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups=fleet.chalkos.dev,resources=fleets/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;create;update
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// The condition of a Fleet's secrets store and its reasons.
const (
	// ConditionSecretsReady is whether the fleet's secrets store holds every cluster of the fleet
	// and the materials their images declare.
	ConditionSecretsReady = "SecretsReady"
	// ReasonSecretsSynced: the store holds every cluster and the materials their images declare.
	ReasonSecretsSynced = "Synced"
	// ReasonImagesUnread: an image of a cluster could not be read, so the store lacks what it
	// declares; its cluster and node CA are there.
	ReasonImagesUnread = "ImagesUnread"
	// ReasonSecretNotFound: the Secret spec.secrets.secretRef names does not exist.
	ReasonSecretNotFound = "SecretNotFound"
	// ReasonSecretsInvalid: the store's Secret holds no secrets file this chalkos reads.
	ReasonSecretsInvalid = "SecretsInvalid"
	// ReasonSyncFailed: the clusters' images declare what the store cannot take.
	ReasonSyncFailed = "SyncFailed"
	// ReasonPaused: the fleet is paused, so the controller changes nothing.
	ReasonPaused = "Paused"
)

// FleetReconciler sets a Fleet ready when its namespace's objects build a fleet, and not ready
// with the error when they do not, as when the namespace holds a second Fleet. It keeps the
// fleet's secrets store: it creates <fleet>-secrets for a fleet without spec.secrets, and adds
// the fleet's clusters and the materials their images declare, as chalkctl secrets sync does. It
// pins each image's tag to a digest in the Fleet's status.images, which the controller reads the
// images by.
type FleetReconciler struct {
	Client client.Client
	// SecretReader reads the secrets store, and the Fleet right before a write of it, past the
	// cache: the manager's API reader, so the controller neither lists nor watches Secrets.
	SecretReader client.Reader
	// Recorder records a store created or synced.
	Recorder events.EventRecorder
	// Retry is how soon the reconciler tries again a store or an image it could not read, or a
	// store it could not sync in full; Resync how often it reads the tags of the fleet's images
	// again.
	Retry, Resync time.Duration
}

// SetupWithManager registers the reconciler. It runs for every Fleet of a namespace when any
// fleet object of the namespace changes.
func (r *FleetReconciler) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).Named("fleet")
	return namespaceWatches(b, inNamespace(r.Client, func() client.ObjectList { return &v1.FleetList{} }), specOrAnnotations, machinePredicate).Complete(r)
}

// Reconcile builds the Fleet's namespace, keeps its secrets store and sets its conditions.
func (r *FleetReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var f v1.Fleet
	if err := r.Client.Get(ctx, req.NamespacedName, &f); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	ready := metav1.Condition{Type: v1.ConditionReady, Status: metav1.ConditionTrue, Reason: ReasonBuilt,
		Message: "the namespace's objects build the fleet"}
	secrets := metav1.Condition{Type: ConditionSecretsReady, Status: metav1.ConditionUnknown, Reason: ReasonBuildFailed,
		Message: "the namespace's objects build no fleet, so the controller does not sync its secrets store"}
	objs, err := kube.List(ctx, r.Client, req.Namespace)
	if err != nil {
		return ctrl.Result{}, err
	}
	before := f.DeepCopy()
	_, resolve := f.Annotations[AnnotationResolveImages]
	images := pinImages(ctx, &f, resolve, time.Now())
	if len(objs.Fleets) == 1 && objs.Fleets[0].Name == f.Name {
		objs.Fleets[0].Status.Images = f.Status.Images
	}
	pinned(&objs)
	if set, err := objs.Build(ctx, fleet.Options{}); err != nil {
		ready.Status, ready.Reason, ready.Message = metav1.ConditionFalse, ReasonBuildFailed, err.Error()
	} else if secrets, err = r.secrets(ctx, &f, set); errors.Is(err, errRetry) {
		// The next reconcile reads the Fleet and its store again.
		return ctrl.Result{RequeueAfter: r.Retry}, nil
	} else if err != nil {
		return ctrl.Result{}, err
	}
	ready.ObservedGeneration, secrets.ObservedGeneration, images.ObservedGeneration = f.Generation, f.Generation, f.Generation
	meta.SetStatusCondition(&f.Status.Conditions, ready)
	meta.SetStatusCondition(&f.Status.Conditions, secrets)
	if c := meta.FindStatusCondition(before.Status.Conditions, ConditionImagesPinned); images.Reason == ReasonTagMoved && (c == nil || c.Message != images.Message) {
		r.Recorder.Eventf(&f, nil, corev1.EventTypeWarning, "TagMoved", "PinImages", "%s", images.Message)
	}
	meta.SetStatusCondition(&f.Status.Conditions, images)
	if err := patchStatus(ctx, r.Client, &f, client.MergeFrom(before), before.Status, f.Status); err != nil {
		return ctrl.Result{}, err
	}
	// A resolve that could not read every image is asked for again by the annotation it keeps.
	if resolve && images.Reason != ReasonImagesUnread {
		if err := r.resolved(ctx, &f); err != nil {
			return ctrl.Result{}, err
		}
	}
	// The controller watches neither Secrets nor registries: it reads them again after a while,
	// and each tag again after Resync, to tell whether it moved.
	switch {
	case secrets.Reason == ReasonImagesUnread || secrets.Reason == ReasonSecretNotFound || secrets.Reason == ReasonSecretsInvalid ||
		images.Reason == ReasonImagesUnread:
		return ctrl.Result{RequeueAfter: r.Retry}, nil
	case len(f.Spec.Images) > 0:
		return ctrl.Result{RequeueAfter: r.Resync}, nil
	}
	return ctrl.Result{}, nil
}

// resolved removes AnnotationResolveImages from f once its images are resolved again, and says
// which digests they are pinned to.
func (r *FleetReconciler) resolved(ctx context.Context, f *v1.Fleet) error {
	var pins []string
	for _, n := range slices.Sorted(maps.Keys(f.Status.Images)) {
		pins = append(pins, n+" "+short(f.Status.Images[n].Digest))
	}
	r.Recorder.Eventf(f, nil, corev1.EventTypeNormal, "ImagesResolved", "PinImages", "resolved the images again: %s", strings.Join(pins, ", "))
	before := f.DeepCopy()
	delete(f.Annotations, AnnotationResolveImages)
	return r.Client.Patch(ctx, f, client.MergeFrom(before))
}

// errRetry is the error of secrets when the store or the Fleet changed while it ran: a write
// conflict, or a Fleet paused or changed since the reconcile read it.
var errRetry = errors.New("the secrets store or the Fleet changed meanwhile")

// secrets keeps f's secrets store in step with the fleet set and returns its condition. Another
// error than errRetry is the API server's.
func (r *FleetReconciler) secrets(ctx context.Context, f *v1.Fleet, set *fleet.Set) (metav1.Condition, error) {
	cond := func(status metav1.ConditionStatus, reason, msg string) metav1.Condition {
		return metav1.Condition{Type: ConditionSecretsReady, Status: status, Reason: reason, Message: msg}
	}
	name := secretstore.Name(f)
	store, err := secretstore.Load(ctx, r.SecretReader, f)
	missing := errors.Is(err, secretstore.ErrNotFound)
	switch {
	case missing && !secretstore.Managed(f):
		return cond(metav1.ConditionFalse, ReasonSecretNotFound, fmt.Sprintf("the Secret %s that spec.secrets.secretRef names does not exist", name)), nil
	case missing && f.Spec.Paused:
		return cond(metav1.ConditionFalse, ReasonPaused, fmt.Sprintf("the fleet is paused, so the controller does not create its secrets store %s", name)), nil
	case errors.Is(err, secretstore.ErrInvalid):
		return cond(metav1.ConditionFalse, ReasonSecretsInvalid, err.Error()), nil
	case err != nil && !missing:
		return metav1.Condition{}, err
	case f.Spec.Paused:
		return cond(metav1.ConditionTrue, ReasonPaused, fmt.Sprintf("the fleet is paused, so the controller reads its secrets store %s and does not change it", name)), nil
	}
	now := time.Now()
	var next clustersecrets.Secrets
	if missing {
		// A new fleet's secrets, as chalkctl gen secrets makes them.
		if next, err = clustersecrets.Generate(now); err != nil {
			return metav1.Condition{}, err
		}
	} else if next, err = store.Secrets.Clone(); err != nil {
		return metav1.Condition{}, err
	}
	var decls []clustersecrets.ClusterDeclarations
	var unread []string
	for _, fc := range set.Clusters {
		cd, u, err := deliver.ClusterDeclarations(set, fc, true)
		if err != nil {
			return cond(metav1.ConditionFalse, ReasonSyncFailed, err.Error()), nil
		}
		decls = append(decls, cd)
		if u != nil {
			unread = append(unread, unreadNote(*u))
		}
	}
	changes, err := next.Sync(decls, now)
	if err != nil {
		return cond(metav1.ConditionFalse, ReasonSyncFailed, err.Error()), nil
	}
	if missing || clustersecrets.AnyChanged(changes) {
		if err := r.unchanged(ctx, f); err != nil {
			return metav1.Condition{}, err
		}
	}
	switch {
	case missing:
		if _, err := secretstore.Create(ctx, r.Client, f, next); errors.Is(err, secretstore.ErrConflict) {
			return metav1.Condition{}, errRetry
		} else if err != nil {
			return metav1.Condition{}, err
		}
		r.Recorder.Eventf(f, nil, corev1.EventTypeNormal, "SecretsCreated", "CreateSecrets",
			"created the secrets store %s with a new OS CA and the clusters %s", name, strings.Join(next.ClusterNames(), ", "))
	case clustersecrets.AnyChanged(changes):
		if err := store.Save(ctx, r.Client, next); errors.Is(err, secretstore.ErrConflict) {
			return metav1.Condition{}, errRetry
		} else if err != nil {
			return metav1.Condition{}, err
		}
		r.Recorder.Eventf(f, nil, corev1.EventTypeNormal, "SecretsSynced", "SyncSecrets", "synced the secrets store %s: %s", name, summary(changes))
	}
	if len(unread) > 0 {
		return cond(metav1.ConditionFalse, ReasonImagesUnread, strings.Join(unread, "; ")), nil
	}
	return cond(metav1.ConditionTrue, ReasonSecretsSynced, fmt.Sprintf("the secrets store %s holds every cluster of the fleet and the materials their images declare", name)), nil
}

// unchanged reads f again past the cache, right before a write of its store, and returns errRetry
// when it is gone, paused or changed since the reconcile read it: a fleet paused while its
// reconcile waited in the queue keeps its store as it is.
func (r *FleetReconciler) unchanged(ctx context.Context, f *v1.Fleet) error {
	var now v1.Fleet
	switch err := r.SecretReader.Get(ctx, client.ObjectKeyFromObject(f), &now); {
	case apierrors.IsNotFound(err):
		return errRetry
	case err != nil:
		return err
	case now.Spec.Paused || now.Generation != f.Generation:
		return errRetry
	}
	return nil
}

// unreadNote says which image of a cluster was not read and why.
func unreadNote(u deliver.Unread) string {
	if u.Err != nil {
		return fmt.Sprintf("Cluster %s: the image %s cannot be read: %v", u.Cluster, u.Image, u.Err)
	}
	return fmt.Sprintf("Cluster %s: the image %s is not built yet", u.Cluster, u.Image)
}

// summary names each material a sync changed and what happened to it, never its value.
func summary(changes []clustersecrets.Change) string {
	var out []string
	for _, c := range changes {
		if c.Changed() {
			out = append(out, fmt.Sprintf("%s/%s %s", c.Cluster, c.Material, c.What))
		}
	}
	return strings.Join(out, ", ")
}
