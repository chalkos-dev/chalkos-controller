---
title: "chalkos-controller"
description: "chalkos-controller, a Kubernetes controller that will manage chalkos clusters"
---

# chalkos-controller

chalkos-controller is a Kubernetes controller that will manage clusters of
[chalkos](https://chalkos.dev/) nodes. It is in development. The repository has the API, its CRDs
and a controller that builds each cluster from its objects, keeps its secrets and reports its
trust, reads every installed node's status, installs nodes that wait in maintenance mode,
delivers config and upgrades images on installed nodes, and runs Operations: rotations,
revocations, node removals, certificate renewals and flavor operations.
[Install the controller](install.md) describes how to install a release or a local build.
[Kinds](kinds.md) describes the API, the [API reference](reference/api.md) lists its fields, and
[How the controller builds a cluster](clusters.md) what the controller does with it.
[How the controller keeps secrets and reaches nodes](nodes.md) describes where the controller keeps
a cluster's secrets, and [How the controller runs changes on a cluster](runs.md) when and how it
changes installed nodes. [Operations](operations.md) describes how to ask for a rotation, a
revocation, a node's removal, a renewal or a flavor operation.

[chalkos's documentation](https://chalkos.dev/) describes how to install, configure and operate
chalkos nodes. The [Kubernetes flavor](https://k8s.chalkos.dev/) and the
[router flavor](https://router.chalkos.dev/) describe the images built on it.
