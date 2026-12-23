---
title: "Release"
description: "How the chalkos controller lets go of a paused cluster, so its objects can be deleted while its nodes keep running"
---

# Release

A release makes the controller let go of a cluster without touching its nodes. Once the cluster
is released, its Cluster, MachinePools, Machines, MachineConfigs and Secrets can be deleted while
the nodes keep running. `chalkctl cluster import` releases a cluster to clean up after an import
that failed, and `chalkctl cluster export` releases one to hand it back to chalkctl.

[Sharing a cluster with chalkctl](course/sharing-a-cluster-with-chalkctl.md), a chapter of the
course, steps through an export that hands a cluster to chalkctl.

## Release a cluster

Pause the Cluster, wait until no run goes on, then set the annotation
`fleet.chalkos.dev/release=true`:

```text
$ kubectl patch cluster site -n chalkos --type merge -p '{"spec":{"paused":true}}'
cluster.fleet.chalkos.dev/site patched
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")].status}'
False
$ kubectl annotate cluster site -n chalkos fleet.chalkos.dev/release=true
cluster.fleet.chalkos.dev/site annotated
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Released")]}'
{"lastTransitionTime":"2026-12-09T14:02:11Z","message":"the controller reads no node of the cluster, and deleting its Machines removes no node","observedGeneration":4,"reason":"Released","status":"True","type":"Released"}
```

While the cluster is released, the controller:

- reads none of its nodes and installs none;
- drops the `fleet.chalkos.dev/remove` finalizer from its Machines, so a Machine deleted now goes
  without the remove phase, and its name is not retired;
- deletes a `<machine>-remove` Operation that waits, such as one created for a Machine deleted
  while the cluster was paused; a remove Operation that runs ends first. Another Operation of
  that name that has not ended stays, and the deleted Machine waits for it with the reason
  `RemoveNameTaken`;
- pins no image, syncs no secrets store and starts no run, maintenance job or Operation.

A release does not stop a run. A run on a paused cluster stops at its next safe point, which is
why the transcript above waits for `Progressing` to turn `False` before it sets the annotation.

When the release is done, delete the objects. Delete the MachinePools and the Machines first, then
the Cluster, the MachineConfigs and the Secrets. A Machine whose Cluster is already gone also goes,
but with a `NameNotRetired` warning event.

## The Released condition

The controller writes the `Released` condition on a Cluster that carries the annotation:

| Annotation | `spec.paused` | `Released` |
| --- | --- | --- |
| none | any | no condition |
| `"true"` | `true` | `True` with reason `Released`, or `False` with reason `Releasing` while a Machine still holds the remove finalizer |
| `"true"` | `false` | `False` with reason `NotPaused`; the controller runs the cluster as before |

`Releasing` names the Machines that still hold the finalizer:

```text
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Released")].message}'
the remove finalizer still holds the Machines w1 and w2
```

A deletion that starts before `Released` is `True` can run the remove phase of a Machine that
still holds the finalizer. Wait for `True` before deleting anything.

The annotation does nothing on a Cluster that is not paused, so a stray annotation cannot let go
of a running cluster.

## Take a cluster back

Remove the annotation, then unpause the Cluster:

```text
$ kubectl annotate cluster site -n chalkos fleet.chalkos.dev/release-
cluster.fleet.chalkos.dev/site annotated
$ kubectl patch cluster site -n chalkos --type merge -p '{"spec":{"paused":false}}'
cluster.fleet.chalkos.dev/site patched
```

The `Released` condition goes away. The controller reads each node again and puts the remove
finalizer back on its Machine.
