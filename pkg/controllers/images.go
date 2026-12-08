package controllers

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/ociimage"
)

// AnnotationResolveImages on a Fleet asks the controller to resolve the references of its images
// again and pin the digests they name now. The controller removes it once it has.
const AnnotationResolveImages = "fleet.chalkos.dev/resolve-images"

// The condition of a Fleet's pinned images and its reasons.
const (
	// ConditionImagesPinned is whether each image of the Fleet is pinned to the digest its
	// reference names.
	ConditionImagesPinned = "ImagesPinned"
	// ReasonPinned: each image is pinned, and each tag names the digest pinned.
	ReasonPinned = "Pinned"
	// ReasonTagMoved: a tag names another digest than the one pinned, which the nodes keep.
	ReasonTagMoved = "TagMoved"
	// ReasonImagesNotPinned: an image of the fleet is pinned to no digest yet, so the controller
	// starts no run of its clusters.
	ReasonImagesNotPinned = "ImagesNotPinned"
)

// headTimeout bounds a registry's answer to the digest of a tag.
const headTimeout = 30 * time.Second

// pinImages pins each image of f's spec in f's status.images and returns the ImagesPinned
// condition. A reference by digest pins that digest. A tag pins the digest it names when the
// controller first reads it, again when the spec gives another reference, and when resolve is
// set; a tag that names another digest later is reported, and the pin stays. A registry that
// does not answer keeps the pin as it was.
func pinImages(ctx context.Context, f *v1.Fleet, resolve bool, now time.Time) metav1.Condition {
	pins := map[string]v1.ResolvedImage{}
	var moved, unread []string
	for _, n := range slices.Sorted(maps.Keys(f.Spec.Images)) {
		ref := f.Spec.Images[n].Source.OCI
		pin, ok := f.Status.Images[n]
		ok = ok && pin.Reference == ref
		digest, err := digestOf(ctx, ref)
		switch {
		case err != nil:
			unread = append(unread, fmt.Sprintf("the image %s cannot be read: %v", n, err))
			if ok {
				pins[n] = pin
			}
		case !ok || resolve:
			at := metav1.NewTime(now).Rfc3339Copy()
			pins[n] = v1.ResolvedImage{Reference: ref, Digest: digest, ResolvedAt: &at}
		default:
			pins[n] = pin
			if digest != pin.Digest {
				moved = append(moved, fmt.Sprintf("the tag %s of the image %s names %s now; the nodes keep %s", ref, n, short(digest), short(pin.Digest)))
			}
		}
	}
	f.Status.Images = nil
	if len(pins) > 0 {
		f.Status.Images = pins
	}
	cond := metav1.Condition{Type: ConditionImagesPinned, Status: metav1.ConditionTrue, Reason: ReasonPinned,
		Message: "each image is pinned to the digest its reference names"}
	switch {
	case len(unread) > 0:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, ReasonImagesUnread, strings.Join(slices.Concat(unread, moved), "; ")
	case len(moved) > 0:
		cond.Status, cond.Reason = metav1.ConditionFalse, ReasonTagMoved
		cond.Message = strings.Join(moved, "; ") + "; annotate the Fleet with " + AnnotationResolveImages + " to pin the new digests"
	}
	return cond
}

// digestOf is the digest of the image manifest ref names: the one a reference by digest gives,
// else the one the registry serves for the tag.
func digestOf(ctx context.Context, ref string) (string, error) {
	r, err := ociimage.ParseReference(ref)
	if err != nil {
		return "", err
	}
	if d, ok := r.(name.Digest); ok {
		return d.DigestStr(), nil
	}
	// One attempt, bounded: the Fleet reconciler tries again after its Retry, and a registry that
	// does not answer holds no worker meanwhile.
	ctx, cancel := context.WithTimeout(ctx, headTimeout)
	defer cancel()
	desc, err := remote.Head(r, remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain),
		remote.WithRetryBackoff(remote.Backoff{Steps: 1}))
	if err != nil {
		return "", err
	}
	return desc.Digest.String(), nil
}

// pinned has the Fleet of objs name each image by the digest its status.images pins, while the
// pin is of the reference its spec gives, and returns the names of the images pinned to none.
func pinned(objs *kube.Objects) []string {
	if len(objs.Fleets) != 1 {
		return nil
	}
	f := &objs.Fleets[0]
	var unpinned []string
	images := make(map[string]v1.Image, len(f.Spec.Images))
	for n, img := range f.Spec.Images {
		pin, ok := f.Status.Images[n]
		r, err := ociimage.ParseReference(img.Source.OCI)
		if ok && err == nil && pin.Reference == img.Source.OCI && pin.Digest != "" {
			img.Source.OCI = r.Context().Digest(pin.Digest).String()
		} else {
			unpinned = append(unpinned, n)
		}
		images[n] = img
	}
	f.Spec.Images = images
	slices.Sort(unpinned)
	return unpinned
}

// imagesPinned passes a change of the images a Fleet's status pins.
var imagesPinned = predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
	o, n := e.ObjectOld.(*v1.Fleet), e.ObjectNew.(*v1.Fleet)
	return !equality.Semantic.DeepEqual(o.Status.Images, n.Status.Images)
}}
