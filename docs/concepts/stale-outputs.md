---
title: "Stale outputs"
description: "How the chalkos controller tracks the outputs of flavor operations that derive from a cluster's materials, and runs them again after a rotation"
---

# Stale outputs

A stale output is an output of a flavor operation made from a material that a rotation has since
changed, such as a kubeconfig whose client certificate the old Kubernetes CA issued. The controller
tracks every `run` Operation whose operation declares `derivesFrom`, and refreshes its outputs
when they go stale.

[Operations and maintenance jobs](course/operations-and-maintenance-jobs.md), a chapter of the
course, steps through a rotation that makes a kubeconfig stale, and through its refresh.

## How outputs go stale

A flavor operation that declares `derivesFrom` makes outputs from the cluster's materials, such as
the Kubernetes flavor's `kubeconfig`, whose client certificate the Kubernetes CA issues. A rotation
of those materials changes what they issue from and what they trust, so the outputs go stale. The
controller keeps such outputs current: it runs the operation again, with the same arguments, into
the same outputs.

A `run` Operation of such an operation records in `status.materials` the version of each material
it derived from, the value it issued from and the values it trusted, and in `status.expires` when
the certificate it issued expires. Its `Stale` condition compares those versions with the cluster's
store on every change of the store:

```text
$ kubectl get cop alice-kubeconfig -n chalkos -o yaml
status:
  phase: Succeeded
  outputs:
    kubeconfig: {secretRef: {name: alice-kubeconfig}}
  materials:
    - {name: ca, issuer: "sha256:c07a9f1342be", trust: ["sha256:c07a9f1342be"]}
  expires: "2026-12-09T18:02:11Z"
  conditions:
    - {type: Progressing, status: "False", reason: Succeeded, message: ran k8s/kubeconfig}
    - {type: Stale, status: "False", reason: Current, message: the outputs were made from the materials as the cluster holds them now}
```

[Conditions](../reference/conditions.md#stale) lists the reasons of `Stale`.

## Refreshing the outputs

The Operation stays `Succeeded` throughout. A refresh wants the cluster's Lease like any
Operation, so it queues ahead of the cluster's runs. While the cluster is paused, the refresh
waits, and the `Stale` condition's message says `the refresh waits: the cluster site is paused`.
It runs once the cluster is unpaused. A failed refresh is tried again,
because an operation with `derivesFrom` only reads. A refresh that succeeds writes the new versions,
the new expiry and `status.refreshed`.

## The Outputs guard

A rotation's finish waits for the outputs its earlier phases made stale, at its
[Outputs guard](finish-guards.md#guards). The guard names each Operation:

```text
$ kubectl get cop -n chalkos
NAME               CLUSTER   OPERATION                    PHASE       STALE   AGE
alice-kubeconfig   site      run k8s/kubeconfig on site   Succeeded   True    2d
site-cas-2026-12   site      rotate site/cas              Paused              2m
$ kubectl get cop site-cas-2026-12 -n chalkos -o jsonpath='{.status.rotation.guards}' | jq .
[
  {
    "kind": "Outputs",
    "name": "outputs",
    "overridable": true,
    "outputs": ["Operation chalkos/alice-kubeconfig"],
    "reason": "1 output derived from ca was issued by the old value, which the finish stops trusting"
  }
]
$ kubectl get cop -n chalkos
NAME               CLUSTER   OPERATION                    PHASE       STALE   AGE
alice-kubeconfig   site      run k8s/kubeconfig on site   Succeeded   False   2d
site-cas-2026-12   site      rotate site/cas              Succeeded           4m
```

Once every Operation the guard lists is current or deleted, the rotation steps again at once. The
finish itself drops the old value from the materials' trust, so the outputs go stale once more;
the controller refreshes them after the finish, and the rotation does not wait for that. An output
whose certificate has expired does not hold the finish.

## Outputs that cannot be refreshed

An Operation that is `NotRefreshable` holds the Outputs guard until it is deleted or `finishNow`
passes the guard; the guard's line says so. Deleting a `run` Operation stops tracking its outputs,
and deletes the Secrets it owns. A copy of an output taken out of the cluster, such as a kubeconfig
copied to a laptop, is not tracked: take a new copy after the refresh.
