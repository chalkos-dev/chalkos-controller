---
title: "Pinned images"
description: "How the chalkos controller pins each image of a Cluster to a digest, and how a moved tag reaches the nodes"
---

# Pinned images

A pinned image is an image of a Cluster's `spec.images` that the controller has resolved to one
digest. The controller upgrades nodes only to pinned digests, so a tag that moves in the registry
changes no node until an operator asks for it.

The Cluster reconciler resolves each image of
the Cluster's `spec.images` once and pins the digest in its `status.images`; a reference by
digest pins that digest. The controller reads the images, and computes the root hashes it compares
and upgrades to, by the pinned digests:

```yaml
status:
  images:
    node-metal:
      reference: registry.site.local/chalkos/node-metal:v1
      digest: sha256:3f1c9a02d4b6…
      resolvedAt: "2026-12-08T09:12:44Z"
  conditions:
    - type: ImagesPinned
      status: "True"
      reason: Pinned
      message: each image is pinned to the digest its reference names
```

[How images are pinned](course/how-images-are-pinned.md), a deep dive of the course, steps a tag
from the registry to the pin, the Machines and the run that follows.

## Where a tag is read

The controller reads a tag as the nodes pull it: through the `Mirror` and `Registry` documents of
the first node, by name, whose pool runs the image, as
[Images in an air gap](clusters.md#images-in-an-air-gap) describes. A Cluster in an air gap can
name its images by tag, and the mirror's answer is the digest the controller pins. With no node
that runs the image, the controller reads the tag from its registry alone, over HTTPS only.

## Images for several architectures

A reference can name an index, which offers the images of several architectures under one tag. The
controller then pins the digest of the index, and each node gets the image of its architecture from
it. Set `architecture` on a Machine or a MachinePool to `x86-64` or `arm64`; the default is `x86-64`.

A tag is only pinned to an index that has an image for the architecture of every Machine that runs
it. Otherwise `ImagesPinned` is `False` with reason `ImagesUnread`, and its message names the
missing architecture. An existing pin stays in use. Without one, the image is [not
pinned](#before-an-image-is-pinned) and the controller starts no run of the Cluster.

A reference by digest is pinned without this check, and a Machine can be added after an index was
pinned. If the index lacks the architecture of a Machine, the controller installs nothing on it, and
the Machine's `Installed` condition is `False` with reason `ImageUnreadable`. The controller also
starts no new run of the Cluster until you change the image or remove the Machine.

A tag that named a single image and now names an index has moved like any other tag: the nodes keep
their image until the Cluster's images are resolved again. Releases of the controller before the one
that builds against chalkos 0.39.0 cannot read an index, so update the controller before you push
one under a tag that a Cluster uses. Before you go back to such a release, change every reference to
an index in `spec.images` to a single image, and check that `status.images` no longer has the digest
of an index.

## When a tag moves

The controller reads each tag again every `--observe-interval`. A tag that names another digest
later does not move the nodes: the pin stays, the Cluster's `ImagesPinned` condition turns
`False` with reason `TagMoved`, and the Cluster gets a `TagMoved` warning event:

```text
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="ImagesPinned")].message}'
the tag registry.site.local/chalkos/node-metal:v1 of the image node-metal names sha256:9b2e4c7a1d05 now; the nodes keep sha256:3f1c9a02d4b6; annotate the Cluster with fleet.chalkos.dev/resolve-images to pin the new digests
```

## Moving the nodes to the new digest

To move the nodes to the digest the tag names now, annotate the Cluster with
`fleet.chalkos.dev/resolve-images`. The controller resolves every image again and pins what each
reference names now. The annotation stays until every image is pinned, so an image whose registry
does not answer is tried again every `--retry-interval`. Once all are pinned, the controller
records an `ImagesResolved` event and removes the annotation. The new pins change the nodes'
desired root hashes, and the next decision starts an upgrade:

```text
$ kubectl annotate cluster site -n chalkos fleet.chalkos.dev/resolve-images=
cluster.fleet.chalkos.dev/site annotated
$ kubectl events -n chalkos --for cluster.fleet.chalkos.dev/site
LAST SEEN   TYPE      REASON           OBJECT         MESSAGE
40m         Warning   TagMoved         Cluster/site   the tag registry.site.local/chalkos/node-metal:v1 of the image node-metal names sha256:9b2e4c7a1d05 now; …
3s          Normal    ImagesResolved   Cluster/site   resolved the images again: node-metal sha256:9b2e4c7a1d05
```

A change of an image's reference in `spec.images` pins the new reference at once, without the
annotation.

## Before an image is pinned

Until every image of the Cluster is pinned, as before the controller first reached the registry or
after a reference changed to one it cannot read, `ImagesPinned` is `False` with reason
`ImagesUnread`. The Cluster then sets `Progressing=False` with reason `ImagesNotPinned`, and the
controller starts no run of it. A run that goes on is not stopped.

An install does not wait for the pin. The controller installs a node in maintenance mode with the
image that the tag names at that moment, as
[Installing a node from maintenance mode](machines.md#installing-a-node-from-maintenance-mode)
describes.
