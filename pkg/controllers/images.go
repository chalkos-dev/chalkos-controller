// The comments // --8<-- mark the section the docs include.

package controllers

import (
	"cmp"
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

// AnnotationResolveImages on a Cluster asks the controller to resolve its image references again
// and pin their current digests. The controller removes the annotation when it is done.
const AnnotationResolveImages = "fleet.chalkos.dev/resolve-images"

// The condition of a Cluster's pinned images, and its reasons.
const (
	// ConditionImagesPinned tells whether each image of the Cluster is pinned to the digest of its
	// reference.
	ConditionImagesPinned = "ImagesPinned"
	// ReasonPinned: all images are pinned, and no tag has moved since.
	ReasonPinned = "Pinned"
	// ReasonTagMoved: a tag now has another digest than the pinned one. The nodes stay on the
	// pinned one.
	ReasonTagMoved = "TagMoved"
	// ReasonImagesNotPinned: an image of the cluster is not pinned to a digest yet, so the
	// controller starts no runs.
	ReasonImagesNotPinned = "ImagesNotPinned"
)

// tagTimeout limits how long resolving a tag to its digest may take.
const tagTimeout = 30 * time.Second

// pinImages pins each image in c's spec to a digest in c's status.images and returns the
// ImagesPinned condition.
//
// A reference by digest is pinned to that digest. A tag is pinned to its current digest when the
// controller first sees it, when the reference in the spec changes, and when resolve is set. If the
// tag moves later, this is reported but the pin does not change. The pin is also kept if the
// registry does not answer.
func pinImages(ctx context.Context, c *v1.Cluster, resolve bool, now time.Time, digestOf func(ref string) (string, error)) metav1.Condition {
	pins := map[string]v1.ResolvedImage{}
	var moved, unread []string
	// --8<-- [start:pin]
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
	// --8<-- [end:pin]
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

// digestOf returns the digest that ref names. For a reference by digest that is the digest itself;
// for a tag it asks the registry. If the tag names an index of several architectures, it is the
// digest of the index, from which each node gets the image of its architecture.
//
// Like Cluster.Artifact, it reads through the Mirror and Registry documents of the first node that
// runs the image. If no node does, or the objects do not build, it asks ref's registry directly
// over HTTPS. objs.Cluster must name its images as its spec does.
//
// If a tag names an index, the index must have an image for each architecture of the nodes that run
// it. Otherwise the error names the missing one. A pin without it would leave the desired image of
// some nodes unknown, and the controller starts no run of a cluster with such a node.
func digestOf(ctx context.Context, sr client.Reader, objs kube.Objects, ref string) (string, error) {
	r, err := ociimage.ParseReference(ref)
	if err != nil {
		return "", err
	}
	if d, ok := r.(name.Digest); ok {
		return d.DigestStr(), nil
	}
	// Try only once and with a timeout, so that a registry that does not answer does not block a
	// worker. The Cluster reconciler tries again after its Retry interval.
	ctx, cancel := context.WithTimeout(ctx, tagTimeout)
	defer cancel()
	var a *ociimage.Artifact
	fc, buildErr := objs.Build(ctx, fleet.Options{Registry: registryReader(ctx, sr, &objs.Cluster)})
	if buildErr == nil {
		a, err = artifactFor(fc, ref)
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
	pin := cmp.Or(a.Index, a.Reference)
	return pin[strings.LastIndex(pin, "@")+1:], nil
}

// artifactFor reads the image that ref names for each architecture of the nodes that run it, and
// returns one of them. If no node runs it, it is read once.
func artifactFor(fc *fleet.Cluster, ref string) (*ociimage.Artifact, error) {
	architectures := map[string]bool{}
	for _, n := range fc.NodeNames() {
		if fc.Spec.Images[fc.Pool(n).Spec.ImageName].Source.OCI == ref {
			architectures[fc.Architecture(n)] = true
		}
	}
	if len(architectures) == 0 {
		return fc.Artifact(ref)
	}
	var a *ociimage.Artifact
	for _, architecture := range slices.Sorted(maps.Keys(architectures)) {
		var err error
		if a, err = fc.ArtifactFor(ref, architecture); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// pinned replaces the image references in objs.Cluster with the digests from its status.images. It
// returns the names of the images that have no pin for the reference in the spec.
func pinned(objs *kube.Objects) []string {
	c := &objs.Cluster
	var unpinned []string
	// --8<-- [start:pinned]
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
	// --8<-- [end:pinned]
	c.Spec.Images = images
	slices.Sort(unpinned)
	return unpinned
}
