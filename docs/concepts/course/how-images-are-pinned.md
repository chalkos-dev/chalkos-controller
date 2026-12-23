---
title: "How images are pinned"
description: "A deep dive of the course: how a tag of a Cluster's images becomes a pinned digest, and what moves the nodes when the tag moves"
---

# How images are pinned

A deep dive of [the course](../index.md#the-course), to read after
[chapter 3](runs-and-the-lease.md). It takes about 30 minutes: 15 for this page and 15 for its
readings. The homework is optional.

## The problem

Chapter 3 ends with a run that compares what each node runs with what it should run. For an
image, what a node should run starts as one line of a Cluster:

```yaml
spec:
  images:
    node-metal:
      source: {oci: "registry.site.local/chalkos/node-metal:v1"}
```

A tag is a name that the next push can move. chalkctl reads a tag once for each command, so one
`chalkctl upgrade` plans and upgrades with one image. The controller has no command that ends. It
reconciles a Cluster for months, comes back to it every few minutes and restarts in the middle of
a run.

A controller that followed the tag would upgrade every cluster that names `v1` on the night a
build is pushed under it. A run that resumes after a restart could end with another image than
it began with, and two nodes of one pool could end on two builds.

This page follows one tag from the registry to the nodes. It shows where the controller asks
what a tag names, and where it never does.

## The picture

Six ideas carry the mechanism:

- A pin is an entry of the Cluster's `status.images`: the reference it was resolved from, the
  digest and the time. The Cluster reconciler writes it, and every other part of the controller
  reads it.
- Before the controller builds a cluster from its objects, it puts `repository@sha256:…` of the
  pin in place of each reference. The desired root hash, an install, a run and an Operation all
  read the image by that digest. Once an image is pinned, one function alone asks the registry
  what its tag names.
- A pin changes in three cases: the image has none, the reference in the spec changed, or the
  Cluster carries the annotation `fleet.chalkos.dev/resolve-images`. A tag that moves is
  reported and changes nothing.
- A tag can name an index, which holds one image for each architecture. The pin is then the
  digest of the index, and each node's image is the entry of its architecture in that index.
- The pin itself moves no node. The root hash of the pinned image does: the reconciler writes it
  to `status.os.desiredRootHash` of each Machine, and the target of a run is computed from it.
- The controller reads an image as a node pulls it: through the `Mirror` and `Registry`
  documents of a node's config.

### A tag that moves

The Cluster `site` of this figure has one image, `node-metal`, which its spec names by the tag
`registry.site.local/chalkos/node-metal:v1`. The tag names an index. `node1` is an x86-64
machine and `node2` an arm64 one. Step through a push under the tag, and then through the
request that moves the nodes.

<figure class="course-figure" id="fig-tag">
--8<-- "docs/concepts/course/figures/pinned-tag.svg"
<figcaption>A tag in a registry, the pin of the Cluster site, the desired root hash of each Machine and the run that follows it.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-tag" markdown>

1. The Cluster reconciler pinned the tag when it first saw the Cluster.
   `status.images.node-metal` holds the reference, the digest of the index and `resolvedAt`. The
   desired root hash of each Machine is the root hash of its architecture's image in that index.
   Both nodes run it, so the cluster has no run.
   { data-lit="tag f-old index-a spec pin cond n1 n2" }
2. A build pushes a new index under `node-metal:v1`. The registry now answers the tag with
   `sha256:9b2e…`, and still serves the old index under its digest. No object of the cluster
   has changed, so nothing reconciles.
   { data-lit="tag" data-set="index-b=staged f-new=active f-old=inactive" data-text="tag-note='names the index 9b2e…'" }
3. The reconciler comes back to a Cluster with images every `--observe-interval`, which is 2
   minutes by default, and then asks the registry what each tag names. `pinImages` finds a pin
   for the same reference and no request to resolve. It keeps the pin and notes that the tag
   moved. `ImagesPinned` turns `False` with the reason `TagMoved`, and the Cluster gets one
   `TagMoved` warning event.
   { data-lit="f-read tag pin" data-set="cond=refused" data-text="cond-note='False, reason TagMoved' cond-event='event: TagMoved, a warning'" }
4. The same reconcile goes on with the pin. `pinned` puts `…/node-metal@sha256:3f1c…` in place
   of the tag before the cluster is built, so the image read for each node is the old one. Each
   desired root hash stays, the target stays, and the decision is `UpToDate`. A Machine added to
   the pool now is installed with the pinned image too.
   { data-lit="pin index-a f-desired n1 n2 run" data-text="run-note='none: no desired root hash has changed'" }
5. The operator decides to take the new build and runs
   `kubectl annotate cluster site -n chalkos fleet.chalkos.dev/resolve-images=`. The annotation
   starts a reconcile that resolves every image again. `digestOf` reads the index that the tag
   names, once for each architecture of the nodes that run the image. An index without an image
   for `arm64` fails here, and the old pin stays.
   { data-lit="f-read tag index-b" data-set="ann=active" data-text="ann-note='set by the operator'" }
6. `pinImages` sets the new pin: the digest of the new index and a new `resolvedAt`.
   `ImagesPinned` is `True` again. The old index has no part in the cluster any more.
   { data-lit="pin cond ann" data-set="pin=active cond=active index-b=active index-a=inactive" data-text="pin-digest='digest: sha256:9b2e…' pin-at='resolvedAt: 14:03:10' cond-note='True, reason Pinned' cond-event='no event yet' ia-note='kept under its digest' ib-note='pinned'" }
7. Still in that reconcile, the cluster is built from the new pin. For each node the reconciler
   reads the image of the node's architecture from the index and writes its root hash to the
   Machine. `UpToDate` turns `False` with the reason `ImageDrift` on both. Then the reconciler
   writes the Cluster's status, records an `ImagesResolved` event and removes the annotation.
   { data-lit="pin f-desired cond" data-set="ann=absent n1=staged n2=staged" data-text="n1-desired='desiredRootHash: c05b…' n1-cond='UpToDate: False, ImageDrift' n2-desired='desiredRootHash: f219…' n2-cond='UpToDate: False, ImageDrift' cond-event='event: ImagesResolved'" }
8. The desired root hashes are part of the target, so the target has changed, and two nodes run
   another image than their pool's. The decision starts an upgrade with the reason `ImageDrift`.
   The run loads the Cluster again, replaces the tag by the pin and reads the index by its
   digest. Each node is sent the reference of its own image by digest, and never the tag.
   { data-lit="pin f-plan index-b" data-set="run=active" data-text="run-note='an upgrade: node1 and node2 run another image' run-ref='planned from sha256:9b2e…, read by digest'" }
9. The controller's pod is replaced while `node1` reboots. The new process remembers no read, so
   its first reconcile asks the registry again. Whatever the tag names by then, the pin in the
   status is the same, and so is the target that the run's record holds. The controller resumes
   the run, which reads `sha256:9b2e…` again and takes `node2` to the build that `node1` got.
   { data-lit="pin f-plan f-run run" data-set="n1=trial" data-text="n1-runs='reboots into c05b…' run-note='resumed after the restart, with the same target'" }
10. The run ends. Each node runs the root hash of its architecture's image in the new index, and
    `UpToDate` is `True`. The next push under `v1` begins at step 2.
    { data-lit="f-run" data-set="n1=active n2=active run=inactive" data-text="n1-runs='rootHash: c05b…' n1-cond='UpToDate: True' n2-runs='rootHash: f219…' n2-cond='UpToDate: True' run-note='none: the upgrade succeeded' run-ref='its target covers the desired root hash of each node'" }

</div>

A change of the reference itself needs no annotation. A spec that names `node-metal:v2` has no
pin for that reference, so the next reconcile pins it and step 7 follows. A reference by digest
is pinned to that digest, and no push can move it.

### Where each read goes

Five reads touch an image. Once the image is pinned, only the first one takes its tag:

| Read | Who reads | What it names | Through whose documents |
| --- | --- | --- | --- |
| What a tag names | `digestOf`, in the Cluster reconciler | the reference of the spec | the first node, by name, of each architecture whose pool runs the image |
| The desired root hash | the Cluster reconciler, at each reconcile | the pin | the same node |
| The plan of a run or an Operation | `loadCluster` | the pin | the node that the run reads first |
| An install | the Machine reconciler | the pin, or the tag while there is none | the installed node's own |
| The pull | chalkd on the node | the digest of the node's image | the node's own |

A source is each endpoint of the `Mirror` for the image's registry, in order, and then the
registry itself. A cluster in an air gap can therefore name its images by tag: the mirror's
answer is the digest that the controller pins, under the repository that the spec names. With no
node that runs the image, or with objects that do not build, `digestOf` asks the registry alone,
over HTTPS.

The controller reads with the docker config of its pod. Where a `Registry` says `cluster`, it
verifies the host by the cluster CAs of the secrets store and presents an admin certificate that
it issues from the store under the name `chalkos-controller`.

### Without a pin, and without a registry

An image whose registry has never answered has no pin. `ImagesPinned` is then `False` with the
reason `ImagesUnread`, and `Progressing` is `False` with the reason `ImagesNotPinned`. The
controller starts no run, and an Operation that runs then ends with an error that holds
`are pinned to no digest`. The reconciler tries again every `--retry-interval`, which is 30
seconds by default.

A registry that stops answering later costs less. The pin stays, and each Machine keeps the
desired root hash in its status. The reconciler cannot read the image again, so it takes the
desired image as unknown and sets `DesiredUnknown`. It then neither starts a run nor stops one
that goes on.

## Read

Read these sections in this order. They take about 15 minutes. Each one comes with something to
look for.

1. [Where a tag is read](../pinned-images.md#where-a-tag-is-read), 1 minute. Look for the node
   whose documents the read goes through.
2. [Images for several architectures](../pinned-images.md#images-for-several-architectures),
   3 minutes. Look for the two ways in which a Cluster comes to an index that lacks a Machine's
   architecture, and for what each of them stops.
3. [When a tag moves](../pinned-images.md#when-a-tag-moves) and
   [Moving the nodes to the new digest](../pinned-images.md#moving-the-nodes-to-the-new-digest),
   2 minutes. Look for how long the annotation stays.
4. [Before an image is pinned](../pinned-images.md#before-an-image-is-pinned), 1 minute. Look
   for what a missing pin does to a run that goes on.
5. [The desired image](../clusters.md#the-desired-image), 2 minutes. Look for what an image that
   cannot be read leaves in the Machine.
6. [Images in an air gap](../clusters.md#images-in-an-air-gap), 4 minutes. Look for what the two
   `cluster` values of a `Registry` mean for the controller, and for whose mirrors read an image
   that several nodes run.
7. [Why does a drifting cluster start no run?](../runs.md#why-does-a-drifting-cluster-start-no-run),
   2 minutes. Look for the two reasons that name an image.

## In the code

One test tells the story of steps 1 to 7. `pinnedTo` checks the pin, the reason of
`ImagesPinned` and the desired root hash of the Machine `n1`:

```go title="pkg/controllers/images_test.go"
--8<-- "pkg/controllers/images_test.go:moved"
```

The decision of steps 3 and 6 is the loop of `pinImages`. `ok` says that the image has a pin for the
reference of the spec, and `resolve` that the Cluster carries the annotation:

```go title="pkg/controllers/images.go"
--8<-- "pkg/controllers/images.go:pin"
```

The other parts of the controller call `pinned`, which rewrites the references of the Cluster
they build from. An image without a pin for its reference keeps the
reference and is returned by name:

```go title="pkg/controllers/images.go"
--8<-- "pkg/controllers/images.go:pinned"
```

The Cluster reconciler holds the pinning, and the chalkos packages hold the read:

| Part | Where |
| --- | --- |
| The annotation, the reasons, `pinImages`, `digestOf`, `artifactFor` and `pinned` | `pkg/controllers/images.go` |
| When the registry is asked, `pin` | `pkg/controllers/cluster.go` |
| The `TagMoved` event, `clusterStatus` | `pkg/controllers/cluster.go` |
| The `ImagesResolved` event and the annotation's removal, `resolved` | `pkg/controllers/secrets.go` |
| What the controller reads with, `registryReader` | `pkg/controllers/registry.go` |
| The desired root hash, in `Reconcile` | `pkg/controllers/cluster.go` |
| `UpToDate` and `ImageDrift` | `pkg/controllers/uptodate.go` |
| The target and the decision, `TargetOf` and `Decide` | `pkg/runs/decide.go` |
| A run or an Operation loads the pinned cluster, `loadCluster` | `pkg/controllers/env.go` |
| An install with the pin, or with the tag, `maintenance` | `pkg/controllers/machine.go` |
| The sources of a read, and the entry of an index | `pkg/ociimage` of chalkos |
| One read for each reference, architecture and load, `Documents.artifact` | `pkg/fleet` of chalkos |
| The type of a pin, `ResolvedImage` | `pkg/fleet/v1alpha1` of chalkos |
| A read and a pin through a cluster registry, as tests | `pkg/controllers/registry_test.go` |

## Check yourself

Answer each question before you open it.

??? question "A pipeline pushes a build under v1 every night, and nobody annotates the Cluster. The registry deletes a manifest two weeks after the last tag left it. What does the cluster do in the third week?"

    It runs on, and the controller changes nothing on it. The pin names an index that the
    registry no longer serves. The reconciler reads the pinned image at every reconcile to know
    the desired root hash, and that read now fails. Each Machine keeps the root hash in its
    status, but the decision has no desired image, so `Progressing` is `False` with the reason
    `DesiredUnknown`. No run starts, not even a delivery of config. A Machine added to the pool
    is not installed, and its `Installed` condition is `False` with the reason `ImageUnreadable`.
    `ImagesPinned` only says `TagMoved`, because the tag itself still resolves. A registry must
    keep every digest that a Cluster pins.

??? question "An upgrade is under way when the operator changes the reference from node-metal:v1 to node-metal:v2. What happens to the run?"

    The image has no pin for the new reference, so the next reconcile pins `v2` without an
    annotation. The desired root hashes change, and with them the target. The run was planned
    from another target, so the decision is `SpecChanged`: the run stops at its next safe point,
    and the controller plans a new one. A node that the first run already upgraded runs another
    image than its pool's again and is upgraded a second time.

??? question "The tag now names an index with an image for x86-64 alone. The Cluster has an arm64 Machine, and the operator sets the annotation. Which image do the nodes get?"

    The one they have. `digestOf` reads the index for each architecture of the nodes that run
    the image, and the read for `arm64` fails with a message that names the missing
    architecture. `pinImages` keeps the old pin and sets `ImagesPinned` to `False` with the
    reason `ImagesUnread`. The annotation stays, so the reconciler tries again every
    `--retry-interval`. A push of an index with both images is then pinned without another
    annotation.

??? question "Two Clusters name the same tag. One was created in March and one in June, after the tag moved. Do their nodes run the same image?"

    No. A pin belongs to one Cluster's status, and each Cluster pins a tag when its reconciler
    first sees it. The March Cluster holds the digest of March and reports `TagMoved`. The June
    Cluster holds the digest of June and reports `Pinned`. A reference by digest in both specs,
    or the annotation on the older Cluster, brings them to one image.

??? question "The controller restarts in the middle of an upgrade, and the registry is down. Does the upgrade go on?"

    Not yet. The new process asks the registry at its first reconcile and gets no answer. The
    pin stays, and `ImagesPinned` says `ImagesUnread`. The desired root hash cannot be read
    either, so the decision is `DesiredUnknown`, and the controller resumes nothing. A node that
    was rebooting finishes its boot by itself. The reconciler tries again every
    `--retry-interval`. Once the registry answers, the target is the one the run's record
    holds, and the controller resumes the run with the same digest.

## Homework

Each exercise needs a checkout of chalkos-controller and Nix, and no cluster. Run the commands
in the development shell, which `nix develop` opens. The first exercise starts the API server of
the test environment.

### Observe: a pin outlasts a push

About 10 minutes. The reconciler of the tests comes back to a Cluster every second.
`TestATagIsPinnedUntilResolvedAgain`, which the section above shows, pushes a second image under
the tag and then waits for the reason `TagMoved`. Change that line so that it waits for the new
digest instead:

```go
eventually(t, pinnedTo(t, ns, tag, second, controllers.ReasonPinned, otherRootHash))
```

`eventually` gives up after 30 seconds. Write down what `status.images` holds by then, and run
the test:

```sh
go test ./pkg/controllers -run 'TestATagIsPinnedUntilResolvedAgain$' -count=1 2>&1 | tail -5
```

??? success "What the test prints"

    ```text
    --- FAIL: TestATagIsPinnedUntilResolvedAgain (34.06s)
        images_test.go:61: context deadline exceeded: pin {Reference:127.0.0.1:37375/lab/test-metal:v1 Digest:sha256:88592c04dc148edc05410a4027801e66409bf92838291f54d8c1a06a276eb768 ResolvedAt:2026-12-23 16:37:30 +0100 CET}, want sha256:a816b0ee0aefa3feaf09063fe7f01455cff7b7447f59d51bc5512c74ce6be017
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-controller/pkg/controllers	34.119s
    FAIL
    ```

    The reconciler asked the registry about thirty times in those 30 seconds. The pin still
    holds the first digest and the time of the first read. Put the line back afterwards.

### Read: who may ask the registry

About 20 minutes. Read `pin` in `pkg/controllers/cluster.go`, `pinImages`, `digestOf` and
`pinned` in `pkg/controllers/images.go`, `loadCluster` in `pkg/controllers/env.go` and the start
of `maintenance` in `pkg/controllers/machine.go`. Answer from the code:

1. The Cluster reconciler runs on every change of a Machine's status. What keeps it from asking
   the registry each time?
2. `ImagesPinned` has the reason `ImagesUnread`. How often is the registry asked then?
3. `pinned` uses a pin only when its `reference` equals the reference of the spec. Which mistake
   does that comparison prevent?
4. `maintenance` ignores what `pinned` returns, and `loadCluster` turns it into an error. What
   does each of them do with an image that has no pin?

??? success "Answers"

    1. `pin` remembers in memory when it last asked for each Cluster. It asks again when that is
       `Resync` ago, when a pin is missing or belongs to another reference, when the condition
       is missing or says `ImagesUnread`, and when the annotation is set. Otherwise it returns
       the condition that the Cluster already has. `Resync` is `--observe-interval`.
    2. At every reconcile, because that reason makes `pin` due. The reconcile asks to come back
       after `Retry`, which is `--retry-interval`. Each tag is tried once, for at most 30
       seconds.
    3. An operator changes the reference, and a run or an install loads the Cluster before the
       Cluster reconciler has pinned the new one. Without the comparison, the old digest would
       stand in for the new reference, and the nodes would get the image that the operator
       moved away from.
    4. `maintenance` installs with the reference of the spec, so a node that waits in
       maintenance mode is installed from the tag while its image has no pin. `loadCluster`
       returns `the images … are pinned to no digest`, so no run and no Operation works on a
       cluster whose image it cannot name by digest.

### Change: a test without a registry

About 20 minutes. `pinImages` takes the read as a function, so a test of it needs neither a
registry nor an API server. Write a test in a new file `pkg/controllers/images_unit_test.go`, in
the package `controllers`, for this case: the spec names `registry.example/node:v2`, the status
holds a pin for `registry.example/node:v1`, and the registry does not answer. Predict the reason
of the condition and what `status.images` holds afterwards. Then log both and run the test:

```sh
go test ./pkg/controllers -run TestAChangedReferenceWithoutARegistry -v
```

??? note "A hint"

    The last argument of `pinImages` has the type `func(ref string) (string, error)`. A function
    that returns an error stands for a registry that does not answer.

??? success "The test and what it prints"

    ```go
    package controllers

    import (
    	"context"
    	"errors"
    	"testing"
    	"time"

    	v1 "github.com/chalkos-dev/chalkos/pkg/fleet/v1alpha1"
    )

    // The registry is down when the reference of a pinned image changes.
    func TestAChangedReferenceWithoutARegistry(t *testing.T) {
    	c := &v1.Cluster{}
    	c.Spec.Images = map[string]v1.Image{"img": {Source: v1.ImageSource{OCI: "registry.example/node:v2"}}}
    	c.Status.Images = map[string]v1.ResolvedImage{"img": {Reference: "registry.example/node:v1", Digest: "sha256:1111"}}
    	down := func(string) (string, error) { return "", errors.New("no answer") }

    	cond := pinImages(context.Background(), c, false, time.Now(), down)
    	t.Logf("ImagesPinned=%s, reason %s: %s", cond.Status, cond.Reason, cond.Message)
    	t.Logf("status.images = %v", c.Status.Images)
    }
    ```

    ```text
    === RUN   TestAChangedReferenceWithoutARegistry
        images_unit_test.go:20: ImagesPinned=False, reason ImagesUnread: the image img cannot be read: no answer
        images_unit_test.go:21: status.images = map[]
    --- PASS: TestAChangedReferenceWithoutARegistry (0.00s)
    PASS
    ok  	github.com/chalkos-dev/chalkos-controller/pkg/controllers	0.042s
    ```

    The pin of `v1` is gone. It belongs to another reference, so `pinImages` does not keep it,
    and the image has no pin until the registry answers for `v2`. The controller starts no run
    in that time. With the reference of the status changed to `v2`, the same test keeps the pin.
    Delete the file afterwards.

## Next

[Chapter 4, The secrets store and access](the-secrets-store-and-access.md), covers the store
from which the controller issues the certificate it presents to a cluster registry.

These pages go deeper:

- [Pinned images](../pinned-images.md) is the full account of the pins and of an index.
- [Conditions](../../reference/conditions.md) lists every reason of `ImagesPinned`,
  `Progressing` and `UpToDate`.
- [Registries and mirrors](https://chalkos.dev/operate/registries/) describes the `Mirror` and
  `Registry` documents, and what `cluster` means for each reader.
- [From modules to an image](https://chalkos.dev/how-it-works/course/from-modules-to-an-image/),
  a chapter of the chalkos course, explains why the root hash is the identity of an image.
- [The cluster registry and the air gap](https://k8s.chalkos.dev/how-it-works/course/the-cluster-registry-and-the-air-gap/),
  a deep dive of the course on chalkos-k8s, follows a pull through the registry that an
  air-gapped cluster serves to itself.
