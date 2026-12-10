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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/chalkos-dev/chalkos/pkg/config"
	"github.com/chalkos-dev/chalkos/pkg/fleet"
	"github.com/chalkos-dev/chalkos/pkg/fleet/kube"
	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
	"github.com/chalkos-dev/chalkos/pkg/ociimage"
)

// AnnotationResolveImages on a Cluster asks the controller to resolve the references of its
// images again and pin the digests they name now. The controller removes it once it has.
const AnnotationResolveImages = "fleet.chalkos.dev/resolve-images"

// The condition of a Cluster's pinned images and its reasons.
const (
	// ConditionImagesPinned is whether each image of the Cluster is pinned to the digest its
	// reference names.
	ConditionImagesPinned = "ImagesPinned"
	// ReasonPinned: each image is pinned, and each tag names the digest pinned.
	ReasonPinned = "Pinned"
	// ReasonTagMoved: a tag names another digest than the one pinned, which the nodes keep.
	ReasonTagMoved = "TagMoved"
	// ReasonImagesNotPinned: an image of the cluster is pinned to no digest yet, so the controller
	// starts no run of it.
	ReasonImagesNotPinned = "ImagesNotPinned"
)

// tagTimeout bounds the read of the digest a tag names.
const tagTimeout = 30 * time.Second

// pinImages pins each image of c's spec in c's status.images and returns the ImagesPinned
// condition. A reference by digest pins that digest. A tag pins the digest it names when the
// controller first reads it, again when the spec gives another reference, and when resolve is
// set; a tag that names another digest later is reported, and the pin stays. A registry that
// does not answer keeps the pin as it was.
func pinImages(ctx context.Context, c *v1.Cluster, resolve bool, now time.Time, digestOf func(ref string) (string, error)) metav1.Condition {
	pins := map[string]v1.ResolvedImage{}
	var moved, unread []string
	for _, n := range slices.Sorted(maps.Keys(c.Spec.Images)) {
		ref := c.Spec.Images[n].Source.OCI
		pin, ok := c.Status.Images[n]
		ok = ok && pin.Reference == ref
		digest, err := digestOf(ref)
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
	c.Status.Images = nil
	if len(pins) > 0 {
		c.Status.Images = pins
	}
	cond := metav1.Condition{Type: ConditionImagesPinned, Status: metav1.ConditionTrue, Reason: ReasonPinned,
		Message: "each image is pinned to the digest its reference names"}
	switch {
	case len(unread) > 0:
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, ReasonImagesUnread, strings.Join(slices.Concat(unread, moved), "; ")
	case len(moved) > 0:
		cond.Status, cond.Reason = metav1.ConditionFalse, ReasonTagMoved
		cond.Message = strings.Join(moved, "; ") + "; annotate the Cluster with " + AnnotationResolveImages + " to pin the new digests"
	}
	return cond
}

// digestOf is the digest of the image manifest ref names: the one a reference by digest gives,
// else the one the tag names, read as Cluster.Artifact reads an image: through the Mirror and
// Registry documents of the first node by name of objs that runs ref, or from ref's registry alone,
// over HTTPS unless a Registry allows plain HTTP, when none does or the objects do not build.
// objs.Cluster names its images by the references of its spec. It reads the manifest and the small
// contract layer: the sources of a read have no HEAD of their own.
func digestOf(ctx context.Context, sr client.Reader, objs kube.Objects, ref string) (string, error) {
	r, err := ociimage.ParseReference(ref)
	if err != nil {
		return "", err
	}
	if d, ok := r.(name.Digest); ok {
		return d.DigestStr(), nil
	}
	// One attempt, bounded: the Cluster reconciler tries again after its Retry, and a registry that
	// does not answer holds no worker meanwhile.
	ctx, cancel := context.WithTimeout(ctx, tagTimeout)
	defer cancel()
	var a *ociimage.Artifact
	fc, buildErr := objs.Build(ctx, fleet.Options{Registry: registryReader(ctx, sr, &objs.Cluster)})
	if buildErr == nil {
		a, err = fc.Artifact(ref)
	} else {
		var sources []ociimage.Source
		sources, err = ociimage.RegistrySources(ref, config.Registries{}, ociimage.Reader{Keychain: authn.DefaultKeychain})
		if err == nil {
			a, err = ociimage.Read(ctx, ref, sources)
		}
		if err != nil {
			err = fmt.Errorf("%w (read from its registry alone, as the cluster's objects do not build: %v)", err, buildErr)
		}
	}
	if err != nil {
		return "", err
	}
	return a.Reference[strings.LastIndex(a.Reference, "@")+1:], nil
}

// pinned has the Cluster of objs name each image by the digest its status.images pins, while the
// pin is of the reference its spec gives, and returns the names of the images pinned to none.
func pinned(objs *kube.Objects) []string {
	c := &objs.Cluster
	var unpinned []string
	images := make(map[string]v1.Image, len(c.Spec.Images))
	for n, img := range c.Spec.Images {
		pin, ok := c.Status.Images[n]
		r, err := ociimage.ParseReference(img.Source.OCI)
		if ok && err == nil && pin.Reference == img.Source.OCI && pin.Digest != "" {
			img.Source.OCI = r.Context().Digest(pin.Digest).String()
		} else {
			unpinned = append(unpinned, n)
		}
		images[n] = img
	}
	c.Spec.Images = images
	slices.Sort(unpinned)
	return unpinned
}
