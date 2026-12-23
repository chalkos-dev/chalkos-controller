---
title: "Concepts"
description: "How chalkos-controller works: a course on the controller for new contributors, and the pages that explain each concept in full"
---

# Concepts

These pages are for operators and contributors who want the mechanism behind a task. They explain
what the controller's kinds mean, what a reconcile does with a cluster and its nodes, and how the
controller shares a cluster with chalkctl.

The section has two kinds of pages. The course teaches the mechanisms in order, one chapter at a
time. The pages under [Mechanisms](#mechanisms) and In depth are the full account of each
mechanism: the course assigns them as reading, and each one stands alone.

## The course

The course teaches how the controller runs chalkos clusters from Kubernetes objects, with the
engine that chalkctl runs from cluster files. It builds on
[the chalkos course](https://chalkos.dev/how-it-works/#the-course), which covers chalkos itself,
and assumes a reader who has written or operated a Kubernetes controller. The landing page of the
chalkos course describes a chapter's structure and the three kinds of homework.

The homework needs a checkout of chalkos-controller and Nix. It runs the repository's Go tests,
some of them against the API server of the test environment, which the development shell
provides. These exercises need no cluster. A chapter that ends with a pointer to a guide on real
machines says what that needs.

The course has seven chapters, to read in this order. Each one builds on the chapters before it.

1. [Clusters as objects](course/clusters-as-objects.md): the kinds that mirror chalkctl's cluster
   files, and the engine that the controller shares with chalkctl.
2. [Reading, installing and trusting nodes](course/reading-installing-and-trusting-nodes.md):
   what a reconcile reads from a node, how a node in maintenance mode is installed, and how the
   cluster's trust reaches it.
3. [Runs and the Lease](course/runs-and-the-lease.md): when a drifting cluster starts a run, how
   the Lease and the nodes' fencing tokens keep a second executor out, and what a restart
   resumes.
4. [The secrets store and access](course/the-secrets-store-and-access.md): the Secret that holds
   a cluster's keys, the other Secrets around a cluster, and who can read or use each.
5. [Operations and maintenance jobs](course/operations-and-maintenance-jobs.md): one-off requests
   such as rotations, their finish guards, stale outputs and the jobs the controller runs
   unasked.
6. [Provisioning machines](course/provisioning-machines.md): how a class's graph of resources
   becomes machines, and how machines are replaced and disrupted.
7. [Sharing a cluster with chalkctl](course/sharing-a-cluster-with-chalkctl.md): how a pause, a
   release and a handover pass one cluster between the controller and chalkctl.

Three deep dives go one level below a chapter. They are optional, and each one stands alone once
its chapter is read:

- [Changing the API](course/changing-the-api.md), after chapter 1: the places one field passes in
  two repositories, from its Go type to the CRD, the cluster files and the reference.
- [How images are pinned](course/how-images-are-pinned.md), after chapter 3: how a tag becomes a
  pinned digest, and what moves the nodes when the tag moves.
- [The class contract](course/the-class-contract.md), after chapter 6: what a class receives from
  the controller, what its author owes in return, and the code that holds each side to it.

## Mechanisms

Each page explains one mechanism in full.

- [Kinds](kinds.md): the eight kinds and what each holds.
- [Clusters](clusters.md): members, desired config versions, images, the secrets store and trust.
- [Machines](machines.md): what the controller reads from a node, installs and trust.
- [Runs](runs.md): when a run starts, how it stops and where it is recorded.
- [Operations](operations.md): rotations, revocations, removals and flavor operations.
- [Provisioning](provisioning.md): classes, Provisions and the objects they make.
- [Replacing and disrupting](disruptions.md): requests to replace or hold a machine.

The pages under In depth each take one part further: [Pause](pause.md), [Release](release.md),
[Lease](lease.md), [Pinned images](pinned-images.md), [Maintenance jobs](maintenance-jobs.md),
[Finish guards](finish-guards.md), [Stale outputs](stale-outputs.md),
[Bootstrap clients](bootstrap-clients.md) and [Access](access.md).
