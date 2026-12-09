---
title: "chalkos-controller"
description: "chalkos-controller, a Kubernetes controller that manages chalkos clusters"
---

# chalkos-controller

chalkos-controller is a Kubernetes controller that runs [chalkos](https://chalkos.dev/) clusters
from Kubernetes objects. A Cluster, its MachinePools and its Machines describe the cluster as
chalkctl's cluster documents do. The controller keeps the cluster's secrets in a Kubernetes Secret,
installs the nodes that wait in maintenance mode, delivers config and upgrades images, and runs
Operations such as rotations, revocations and node removals. ProvisionClasses make the machines and
load balancers a cluster runs on, such as KubeVirt virtual machines.

```text
$ kubectl get clusters,cmach -n prod
NAME                             FLAVOR   READY   PAUSED   RUN         AGE
cluster.fleet.chalkos.dev/prod   k8s      True    false    Succeeded   3d

NAME                                                 CLUSTER   POOL            ADDRESS       PHASE     UP-TO-DATE   AGE
machine.fleet.chalkos.dev/prod-control-plane-x7k2q   prod      control-plane   10.200.0.21   Running   True         3d
machine.fleet.chalkos.dev/prod-workers-m4tzp         prod      workers         10.200.0.22   Running   True         3d
```

## Where to start

- [Install](get-started/install.md) the controller from a release's `install.yaml` or its Helm
  chart.
- The concepts describe the kinds and what the controller does with them:
  [Kinds](concepts/kinds.md), [Clusters](concepts/clusters.md), [Machines](concepts/machines.md),
  [Runs](concepts/runs.md), [Operations](concepts/operations.md) and
  [Provisioning](concepts/provisioning.md).
- The reference lists every [field](reference/api.md), [flag](reference/flags.md),
  [condition](reference/conditions.md) and [event](reference/events.md).

[chalkos's documentation](https://chalkos.dev/) describes how to build, install and operate chalkos
nodes. The [Kubernetes flavor](https://k8s.chalkos.dev/) and the
[router flavor](https://router.chalkos.dev/) describe the images built on it.
