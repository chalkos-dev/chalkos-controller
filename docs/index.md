---
title: "chalkos-controller"
description: "chalkos-controller, a Kubernetes controller that will manage chalkos fleets"
---

# chalkos-controller

chalkos-controller is a Kubernetes controller that will manage fleets of
[chalkos](https://chalkos.dev/) nodes. It is in development. The repository has the API, its CRDs
and a controller that reads a fleet from its objects, keeps its secrets and reads every installed
node's status, and installs nodes that wait in maintenance mode.
[Kinds](kinds.md) describes the API, the [API reference](reference/api.md) lists its fields, and
[How the controller reads a fleet](fleet.md) what the controller does with it.
[How the controller keeps secrets and reaches nodes](nodes.md) describes where the controller keeps
a fleet's secrets.

[chalkos's documentation](https://chalkos.dev/) describes how to install, configure and operate
chalkos nodes. The [Kubernetes flavor](https://k8s.chalkos.dev/) and the
[router flavor](https://router.chalkos.dev/) describe the images built on it.
