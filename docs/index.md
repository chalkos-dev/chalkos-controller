---
title: "chalkos-controller"
description: "chalkos-controller, a Kubernetes controller that will manage chalkos fleets"
---

# chalkos-controller

chalkos-controller is a Kubernetes controller that will manage fleets of
[chalkos](https://chalkos.dev/) nodes. It is in development. The repository has the API, its CRDs
and a controller manager without reconcilers. [Kinds](kinds.md) describes the API.

[chalkos's documentation](https://chalkos.dev/) describes how to install, configure and operate
chalkos nodes. The [Kubernetes flavor](https://k8s.chalkos.dev/) and the
[router flavor](https://router.chalkos.dev/) describe the images built on it.
