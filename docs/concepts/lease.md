---
title: "Lease"
description: "The cluster Lease that the chalkos controller's runs and Operations hold, how a holder loses it, and what a controller restart does to a run"
---

# Lease

A cluster's Lease is the lock that lets one executor at a time run the cluster from Kubernetes. It
is the `coordination.k8s.io` Lease `chalkos-cluster-<cluster>` in the Cluster's namespace. The
controller's [runs](runs.md), [maintenance jobs](maintenance-jobs.md) and
[Operations](operations.md) all take it, and an executor that holds it records its run in the
Cluster's `status.run`.

[Runs and the Lease](course/runs-and-the-lease.md), a chapter of the course, steps through one run
and shows where the Lease and the nodes' fencing tokens keep a second executor out.

## How the controller holds the Lease

The controller takes the Lease before it reads anything for a run, renews it every third of
`--run-lease-duration` (1 minute by default), and releases it when the run ends. The holder
identity is the executor with the process ID and a random suffix:

```text
$ kubectl get lease chalkos-cluster-site -n chalkos
NAME                   HOLDER                                                       AGE
chalkos-cluster-site   controller/chalkos-controller-6d9f7-x2kq8#1-K3QF7ZPA          3d
```

Operations go first. While one waits for the Lease, the cluster's run stops at its next safe point
and none starts, with reason `OperationQueued`;
[How Operations and runs share a cluster](operations.md#how-operations-and-runs-share-a-cluster)
describes the order.

While another executor holds the Lease, such as a controller pod that died, the controller starts
nothing, sets `LeaseHeld`, and tries again every half of `--run-lease-duration`:

```text
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
the Lease chalkos-cluster-site is held by controller/chalkos-controller-6d9f7-q8m4z#1-7TWD2KXN, renewed at 2026-12-08T10:20:11Z; the controller tries again
```

chalkctl does not take the Lease. It runs the cluster from files and meets the controller only on
the nodes, as [Working on a cluster with chalkctl](pause.md#working-on-a-cluster-with-chalkctl)
describes.

## How a holder loses the Lease

A holder that stops renewing loses the Lease once `RenewTime` plus its duration lies behind the
next executor's clock, so the executors' clocks must agree, as NTP keeps them. A run that cannot
renew its Lease before it lapses sends nothing more. The fencing token protects the nodes on top
of that: an executor that took over raised the nodes to a newer token, so they refuse the old one.

The token stays in `status.run.fence`; the Lease carries none.

## After a controller restart

The run's record lives in `status.run`, so a run outlives the controller's pod. A pod that is
stopped, or that loses leadership, cancels its runs, which record where they stopped, waits for
them, and releases each cluster's Lease. A pod that dies leaves its run `Running` and its Lease
held until it lapses.

The next controller resumes its unfinished run of the same target under the next token: the run
keeps its ID, `status.run.fence` moves to the next generation, the record lists the resume in
`resumes`, and the Cluster gets a `RunResumed` event. Until the dead pod's Lease lapses, the new
pod reports `LeaseHeld` with the dead pod as the holder:

```text
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.run.id} {.status.run.fence} {.status.run.state}'
site-20261208-42 site/43 Running
```

A run whose target changed while the controller was down is not resumed. The controller plans a
new one, after any trial the old run left open has ended.

The controller keeps two things in memory alone, so a restart forgets them:

- When it last read each node. A run that succeeded starts no other run of its target until the
  controller read each drifting node after the run ended, and after a restart each node counts as
  unread until the controller reads it again, within `--observe-interval`. A read counts for the
  Machine it was made for: a Machine deleted and created again under its name, or moved to another
  address, counts as unread too.
- When a run last failed to start. The `--run-retry` wait of a run that never saved a record
  starts over, so the first reconcile after a restart tries again at once. The wait of a run that
  failed, paused or was fenced out comes from its record and survives the restart.
