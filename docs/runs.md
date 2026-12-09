---
title: "How the controller runs changes on a cluster"
description: "When the chalkos controller delivers config, upgrades images, brings a cluster up and runs its maintenance jobs, where it records each run, how it shares the cluster's Lease, and how a cluster passes between chalkctl and the controller"
---

# How the controller runs changes on a cluster

The controller changes a cluster's installed nodes in runs, the same runs that `chalkctl upgrade`
and `chalkctl config apply` make: it plans a run, takes a fencing token over the cluster's nodes,
and takes the nodes through the run with chalkos's SDK. This page describes when the controller
starts a run, where it records it, what pausing or editing a cluster does to it, and how a cluster
passes between chalkctl and the controller. chalkos's
[Runs, fencing and resuming](https://chalkos.dev/operate/runs/) explains runs, records and fencing
tokens in general.

In short:

```sh
kubectl get cluster site -n fleet-site                       # the RUN column: the last run's state
kubectl get cluster site -n fleet-site -o yaml               # status.run and the Progressing condition
kubectl get cmach -n fleet-site                              # Updating while a run changes a node
kubectl events -n fleet-site --for cluster.fleet.chalkos.dev/site
kubectl patch cluster site -n fleet-site --type merge -p '{"spec":{"paused":true}}'
```

## When does a run start?

The controller decides about each Cluster each time it reconciles it: after a change to the
Cluster or to one of its objects, after the controller read one of the cluster's nodes anew, when a run
ends, and at least every `--observe-interval`. It compares what each node runs, as its Machine's
`status.os.rootHash` and `status.config.running` say, with what it should run,
`status.os.desiredRootHash` and `status.config.desired`. It then starts one of three runs:

1. An upgrade, when a node runs another image than its pool's. The upgrade also delivers the
   node's desired config with the new image, so a node that drifts in both gets one run.
2. A config delivery, when no node needs an upgrade and a node runs another config than its
   desired one.
3. A bring-up alone, when every node runs its image and config, and the cluster's images declare a
   bootstrap that the secrets store does not record yet.

With none of these to do, the controller runs a [maintenance job](#maintenance-jobs): the
cluster's pending revocations, or the renewal of node certificates that are due. An
[Operation](operations.md) of the cluster goes before all of them.

A new delivery brings the cluster up first, as `chalkctl config apply` does. An upgrade and a
resumed run do not, as `chalkctl upgrade` and `config apply --resume` do not: a bring-up reaches
every node, and a node that is down would fail it.

A run changes only the nodes the controller reaches and that are not locked. A locked node, one
with `locked: true` in its Machine or in its pool's entry, is never changed, and its drift starts
no run. A node the controller does not reach, with `Ready=False`, is left out of the run and named
in the message. The run still raises every node it reaches, locked ones included, to its fencing
token, so an older executor cannot change them while it runs.

A cluster has at most one run at a time. The run takes its rollout from the Cluster's and the
pools' `rollout`: the smallest `maxUnavailable` of the nodes it changes, the shortest `trial` when
every one of those nodes has one, and `allowDisruption` when all of them allow it. An upgrade
takes no trial.

The Cluster's `Progressing` condition says what the controller decided and why. It is `True` while
a run changes the cluster's nodes, or is being stopped, and `False` otherwise:

```text
$ kubectl get cluster site -n fleet-site
NAME   FLAVOR   READY   PAUSED   RUN       AGE
site   k8s      True    false    Running   3d
$ kubectl get cluster site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Progressing")]}' | jq .
{
  "type": "Progressing",
  "status": "True",
  "reason": "ConfigDrift",
  "message": "delivering config: node2 runs another config than the desired one; node3 not reached and left out",
  "observedGeneration": 4,
  "lastTransitionTime": "2026-12-08T10:14:02Z"
}
```

| Reason | Status | Meaning |
|---|---|---|
| `OperationQueued` | `True` or `False` | An Operation of the cluster, named in the message, waits for the cluster's Lease or holds it: a run that goes on stops at its next safe point (`True`), and no run starts (`False`). See [How Operations and runs share a cluster](operations.md#how-operations-and-runs-share-a-cluster). |
| `ImageDrift` | `True` | An upgrade started: the message names the nodes that run another image than their pool's. |
| `ConfigDrift` | `True` | A delivery started: the message names the nodes that run another config. |
| `BringUp` | `True` | A bring-up started, as the cluster's bootstrap is not recorded. |
| `Resume` | `True` | The controller resumed its own unfinished run, named in the message. |
| `PendingRevocations` | `True` | The maintenance job `revocations` started: the message names the pending revocations. |
| `CertificatesDue` | `True` | The maintenance job `renew` started: the message names the nodes whose certificates are due. |
| `Running` | `True` | A run goes on. |
| `SpecChanged` | `True` | The desired images or config changed while a run went on; the run stops at its next safe point and the controller plans again. |
| `Paused` | `True` or `False` | The Cluster is paused: a run that goes on stops at its next safe point (`True`), and no run starts (`False`). |
| `UpToDate` | `False` | Every node the controller reaches runs its desired image and config, or a run just succeeded and the controller waits to read its nodes again. The message names an unfinished run of the controller that this leaves with nothing to do. |
| `RetryWait` | `False` | A run failed, was fenced out or failed to start; the controller tries again after `--run-retry`. |
| `Degraded` | `False` | The cluster's health is not OK: the engine refused to start the run, or the run paused for longer than its maximum pause. The controller tries again after `--run-retry`. |
| `RolledBack` | `False` | The last delivery ended with its trial rolled back. The controller tries again once the desired config changes. |
| `TrialWait` | `False` | An unfinished run of an earlier target left a config trial open. The controller starts a new run once the trial's deadline passed and the node rolled back. |
| `ForeignRun` | `False` | `status.run` holds an unfinished run of another executor; see [Runs of another executor](#runs-of-another-executor). |
| `LeaseHeld` | `False` | Another executor holds the cluster's Lease; see [The cluster's Lease](#the-clusters-lease). |
| `ImagesNotPinned` | `False` | An image of the Cluster is not pinned to a digest yet; see [Pinned images](#pinned-images). |
| `DesiredUnknown` | `False`, or `True` with `Running` | The desired image or config of a node is not known; the controller neither starts nor stops a run. |
| `NodeConfigFailed` | `False` | The config of some nodes does not build. The Cluster's `Ready` condition gives the error. |

The `Initialized` condition says whether the cluster needs a bring-up: `True` with reason
`Bootstrapped` or `NoBootstrap`, `False` with `NotBootstrapped` while the store does not record
the bootstrap the images declare.

### Why does a drifting cluster start no run?

A cluster whose nodes drift can still wait, for one of these reasons:

- The desired image or config of a node is not known, as while its pool's image does not answer
  from the registry or a `kubernetes://` Secret source does not resolve. The desired value would
  change the cluster's target, so the controller neither starts a run nor stops one that goes on.
  It sets `DesiredUnknown` and tries again every minute.
- A run failed, was fenced out or paused, or failed to start, as when planning could not read the
  registry. The controller waits `--run-retry` (5 minutes by default) after the run's record was
  last saved, or after the start failed, and then resumes the run or starts it again:

  ```text
  run site-20261208-42 failed; the controller resumes it in 4m12s
  the run failed to start: the images node-metal are pinned to no digest; the controller tries again in 5m0s
  ```

- The cluster's health is not OK. The controller does not start a run on a degraded cluster, as
  `chalkctl` does not without `--allow-degraded`, and it has no way to give that flag. It sets
  `Degraded` and tries again after `--run-retry`. A run that becomes degraded part way pauses at its
  next safe point, waits for the health to settle for up to 30 minutes, and then stops `Paused`;
  the controller resumes it after `--run-retry`:

  ```text
  run site-20261208-42 paused: the cluster's health says Degraded (etcd: 1 of 3 members unhealthy); the controller resumes it in 3m40s
  ```

- The last delivery rolled back. A trial that nothing confirmed rolls the node back to the config
  from before, and the run ends `RolledBack`. Delivering the same config again would roll back the
  same way, so the controller waits for a change of the desired config.
- A run just succeeded. A drift the controller read before the run ended may be one the run
  removed, so it starts no other run of the same target until it read each drifting node again.
- An unfinished run of the controller planned from another target left a trial open. A fresh run
  refuses a node with an open trial, so the controller waits for the trial's deadline, after which
  the node rolls back by itself (`TrialWait`).

## Maintenance jobs

When every node the controller reaches runs its desired image and config and the cluster needs no
bring-up, the controller runs two kinds of maintenance job. Neither changes a node's image or
config, and neither saves a run record; each takes a fencing token over the cluster's nodes,
which moves `status.run.fence`, as any run does.

- `revocations` runs the cluster's pending revocations: those whose flavor did not take them when
  the lists changed, which the Cluster's `status.trust.pending` lists. It runs at most once every
  `--run-retry`. Every run and every Operation runs them first anyway.
- `renew` renews the node certificates that are due, from `status.os.certificateRenewAt` of their
  Machines, on the unlocked nodes the controller reaches. It renews a node only once the
  controller read the node after the last renewal ended. It runs only on clusters whose nodes do
  not renew their certificates themselves; the Kubernetes flavor's do.

```text
$ kubectl get cluster site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
renewing the node certificates of node2 and node3, which are due
$ kubectl events -n fleet-site --for cluster.fleet.chalkos.dev/site
LAST SEEN   TYPE     REASON         OBJECT         MESSAGE
40s         Normal   RunStarted     Cluster/site   renewing the node certificates of node2 and node3
31s         Normal   RunSucceeded   Cluster/site   renewed the node certificates of node2 and node3
```

A maintenance job that fails gets a `RunFailed` event and is tried again after `--run-retry`.
Neither job runs on a paused cluster, nor while an Operation of the cluster waits for its Lease.
A delivery or an upgrade also renews the due certificate of each node it changes.

## Where is a run recorded?

The controller records each run in four places: the Cluster's `status.run`, each changed Machine's
`status.update` and phase, Events of the Cluster, and its own log.

### Cluster.status.run

`status.run` is the record of the cluster's last run. It holds a summary for kubectl and, in
`record`, the engine's full run record, which a resume continues from:

```text
$ kubectl get cluster site -n fleet-site -o yaml
status:
  run:
    id: site-20261208-42
    kind: deliver
    executor: controller/chalkos-controller-6d9f7-x2kq8
    fence: site/42
    state: Running
    started: "2026-12-08T10:14:03Z"
    updated: "2026-12-08T10:14:31Z"
    target: sha256:7a0c51e2b4d9…
    current: [node2]
    last: "node2: delivering config d2935c0e4b1a on trial until 2026-12-08T10:24:31Z"
    version: 6
    record:
      apiVersion: engine.chalkos.dev/v1alpha1
      id: site-20261208-42
      cluster: site
      kind: deliver
      state: Running
      inputs: {command: chalkos-controller, nodes: [node1, node2], maxUnavailable: 1, try: 10m0s, …}
      plan:
        - stage: deliver
          delivery: live
          state: Running
          waves: [[node1], [node2]]
          nodes:
            node1: {state: Done}
            node2: {state: Trial, step: ensure-delivered}
      trail: {last: "node2: delivering config d2935c0e4b1a on trial until 2026-12-08T10:24:31Z", entries: 9}
      …
```

| Field | Meaning |
|---|---|
| `id` | The run's ID: the cluster, the day and the generation of the token the run started with. A resumed run keeps its ID. |
| `kind` | `deliver` or `upgrade`. A bring-up alone records only its token, with no ID. |
| `executor` | Who ran it last: `controller/<pod>` for the controller. |
| `fence` | The token the run holds, `<cluster>/<generation>`. Every node refuses changes under an older token with `chalkos.dev/STALE_FENCE`. |
| `state` | `Running`, `Paused`, `Stopped`, `Failed`, `Fenced`, `Succeeded` or `RolledBack`. `Running` also marks a run whose executor stopped without recording why, as when its pod died. |
| `reason` | Why a run that is not `Running` stands where it does: `requested` for a run asked to stop, the newer token for a `Fenced` one, `ClusterDegraded` for a `Paused` one. |
| `target` | A digest of every node's desired image, desired config and lock, which the controller planned the run from. A run whose target is no longer the cluster's is stopped and planned again. |
| `current` | The nodes the run works on now. |
| `last` | The last line of the run's trail. |
| `version` | Moves on with each save of the record. A writer saves only over the version it read, so two writers never overwrite each other's record. |

The record stays until the cluster's next run replaces it. Neither the summary nor the record
holds a Secret value: the controller replaces the value of each Secret document of the cluster's
nodes in every line, error and reason with `<redacted>` before it saves them.

### Machine.status.update and the Updating phase

Each Machine of the run gets its place in the run in `status.update`: the run's ID, how the run
changes the node (`live` for config alone, `reboot` for an image), the node's state and step in
the run, when the run last sent it a change, and why it failed. While the run is `Running` and the
node is part way through, the Machine's phase is `Updating`:

```text
$ kubectl get cmach -n fleet-site
NAME    CLUSTER   POOL      ADDRESS        PHASE      UP-TO-DATE   AGE
node1   site      servers   192.168.1.11   Running    True         3d
node2   site      servers   192.168.1.12   Updating   False        3d
node3   site      servers   192.168.1.13   Running    False        3d
$ kubectl get cmach node2 -n fleet-site -o jsonpath='{.status.update}' | jq .
{
  "run": "site-20261208-42",
  "delivery": "live",
  "state": "Trial",
  "step": "ensure-delivered",
  "dispatched": "2026-12-08T10:14:31Z"
}
```

A node that is `Pending`, `Done`, `FellBack` or `Failed` in the run is not `Updating`, nor is a
node that a stopped or failed run left part way, since no run changes it then. A node that reboots
in an upgrade turns `Unreachable` while the controller cannot read it, and `Updating` again once
it answers. `status.update` stays after the run ends, with the node's last state.

### Events

The controller records the start and the end of each run as Events of the Cluster:

```text
$ kubectl events -n fleet-site --for cluster.fleet.chalkos.dev/site
LAST SEEN   TYPE      REASON          OBJECT         MESSAGE
3h          Normal    RunStarted      Cluster/site   upgrade of 3 nodes
3h          Normal    RunSucceeded    Cluster/site   run site-20261208-41 succeeded
12m         Normal    RunStarted      Cluster/site   deliver of 2 nodes
5m          Normal    RunStopped      Cluster/site   run site-20261208-42 stopped at a safe point (requested)
2m          Normal    RunResumed      Cluster/site   resuming run site-20261208-42 (deliver) of 2 nodes
10s         Normal    RunSucceeded    Cluster/site   run site-20261208-42 succeeded
```

| Reason | Type | Meaning |
|---|---|---|
| `RunStarted` | Normal | A delivery, upgrade, bring-up or maintenance job started. |
| `RunResumed` | Normal | The controller resumed its unfinished run. |
| `RunSucceeded` | Normal | The run took every node where it should, or the bring-up is done. |
| `RunStopped` | Normal | The run stopped at a safe point, as it was asked to. |
| `RunFenced` | Warning | A node accepted a newer token from another executor; the message names it. |
| `RunRolledBack` | Warning | The delivery's trial was rolled back. |
| `RunFailed` | Warning | The run failed; the message names the node and the error. |
| `RunNotStarted` | Warning | The controller could not prepare the run, as when the cluster's objects do not build it or the secrets store cannot be read. |

### The trail in the log

The full trail, every line the run prints, goes to the controller's log with the key `cluster`.
`status.run.last` holds only the last line, and `record.trail.entries` the count:

```text
$ kubectl logs -n chalkos-system deploy/chalkos-controller | grep '"cluster":"fleet-site/site"'
{"level":"info","ts":"2026-12-08T10:14:04Z","msg":"node1: delivering config d2935c0e4b1a on trial until 2026-12-08T10:24:04Z","cluster":"fleet-site/site"}
{"level":"info","ts":"2026-12-08T10:14:30Z","msg":"node1 keeps config d2935c0e4b1a: the trial is confirmed","cluster":"fleet-site/site"}
{"level":"info","ts":"2026-12-08T10:14:31Z","msg":"node2: delivering config d2935c0e4b1a on trial until 2026-12-08T10:24:31Z","cluster":"fleet-site/site"}
```

The log lines are redacted like the record. The log is the only copy of the full trail, so keep
the controller's logs as long as a run's history matters.

## The cluster's Lease

The controller runs a cluster only while it holds the cluster's Lease: the `coordination.k8s.io`
Lease `chalkos-cluster-<cluster>` in the Cluster's namespace. It takes the Lease before it reads
anything for the run, renews it every third of `--run-lease-duration` (1 minute by default), and
releases it when the run ends. The holder identity is the executor with the process ID and a
random suffix:

```text
$ kubectl get lease chalkos-cluster-site -n fleet-site
NAME                   HOLDER                                                       AGE
chalkos-cluster-site   controller/chalkos-controller-6d9f7-x2kq8#1-K3QF7ZPA          3d
```

The Lease is the lock of every executor that runs a cluster from Kubernetes and records the run in
`status.run`. The cluster's [Operations](operations.md) take it too, and go first: while one waits
for the Lease, the cluster's run stops at its next safe point and none starts, with reason
`OperationQueued`. chalkctl does not take the Lease yet; a chalkctl that runs a cluster from its
Kubernetes namespace is planned in [chalkos#370](https://github.com/chalkos-dev/chalkos/issues/370).
While another executor holds it, the controller starts nothing, sets `LeaseHeld`, and tries again every half of
`--run-lease-duration`:

```text
$ kubectl get cluster site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
the Lease chalkos-cluster-site is held by chalkctl/alice@x1#4121-9MXQ2B7L, renewed at 2026-12-08T10:20:11Z; the controller tries again
```

A holder that stops renewing loses the Lease once `RenewTime` plus its duration lies behind the
next executor's clock, so the executors' clocks must agree, as NTP keeps them. A run that cannot
renew its Lease before it lapses sends nothing more. The fencing token protects the nodes on top
of that: an executor that took over raised the nodes to a newer token, so they refuse the old one.

The token stays in `status.run.fence`; the Lease carries none.

## Pausing and changing a cluster while it runs

A run stops only at a safe point: between waves, or where a node waits with nothing in flight. A
node that reboots finishes its boot first, and a config on trial stays on trial and rolls back at
its deadline unless a later run confirms it.

`paused: true` on the Cluster asks the run to stop at its next safe point. The run
ends `Stopped` with reason `requested`, and no run, maintenance job or
[Operation](operations.md#how-operations-and-runs-share-a-cluster) starts while the pause lasts.
The job of an Operation that holds the Lease when the pause begins goes on until it ends; what
the Operation does after that waits for the unpause:

```text
$ kubectl patch cluster site -n fleet-site --type merge -p '{"spec":{"paused":true}}'
cluster.fleet.chalkos.dev/site patched
$ kubectl get cluster site -n fleet-site -w
NAME   FLAVOR   READY   PAUSED   RUN       AGE
site   k8s      True    true     Running   3d
site   k8s      True    true     Stopped   3d
$ kubectl get cluster site -n fleet-site -o jsonpath='{.status.run.reason}'
requested
```

Once the pause ends, the controller resumes the stopped run when the cluster's target is still
the one the run was planned from. If every node it reaches already runs its desired image and
config, as after the operator changed them with chalkctl, the controller takes the stopped run as
done and resumes nothing; see [Handing a cluster to chalkctl](#handing-a-cluster-between-chalkctl-and-the-controller). A
paused cluster still has its nodes read into their Machines.

A change of the desired state while a run goes on, such as an edited MachineConfig, a new image
in the Cluster, or a node locked or unlocked, changes the cluster's target. The controller asks the
run to stop at its next safe point (`SpecChanged`), and then plans a new run from what the nodes
run. The stopped run is not resumed, as its plan was made for the old target.

## After a controller restart

The run's record lives in `status.run`, so a run outlives the controller's pod. A pod that is
stopped, or that loses leadership, cancels its runs, which record where they stopped, waits for
them, and releases each cluster's Lease. A pod that dies leaves its run `Running` and its Lease held until it lapses.

The next controller resumes its unfinished run of the same target under the next token: the run
keeps its ID, `status.run.fence` moves to the next generation, the record lists the resume in
`resumes`, and the Cluster gets a `RunResumed` event. Until the dead pod's Lease lapses, the new
pod reports `LeaseHeld` with the dead pod as the holder:

```text
$ kubectl get cluster site -n fleet-site -o jsonpath='{.status.run.id} {.status.run.fence} {.status.run.state}'
site-20261208-42 site/43 Running
```

A run whose target changed while the controller was down is not resumed. The controller plans a
new one, after any trial the old run left open has ended.

The controller keeps two things in memory alone, so a restart forgets them:

- When it last read each node. A run that succeeded starts no other run of its target until the
  controller read each drifting node after the run ended, and after a restart each node counts as
  unread until the controller reads it again, within `--observe-interval`.
- When a run last failed to start. The `--run-retry` wait of a run that never saved a record
  starts over, so the first reconcile after a restart tries again at once. The wait of a run that
  failed, paused or was fenced out comes from its record and survives the restart.

## Runs of another executor

The controller resumes only its own runs, whose executor starts with `controller/`. An unfinished
run in `status.run` of another executor is neither resumed nor replaced. The controller sets `ForeignRun` and runs nothing on the cluster:

```text
$ kubectl get cluster site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
run site-20261208-44 of chalkctl/alice@x1 is unfinished (Failed); the controller starts no run until it is finished with chalkctl or marked abandoned
```

Finish the run with the executor that started it, or mark it abandoned with the annotation
`fleet.chalkos.dev/abandon-run` on the Cluster, whose value is the run's ID:

```sh
kubectl annotate cluster site -n fleet-site fleet.chalkos.dev/abandon-run=site-20261208-44
```

The controller then treats that run as over and plans a new one from what the nodes run. The
annotation works on the controller's own runs too: an abandoned run of the controller is not
resumed after a pause or a failure. The annotation names one run, so it does nothing once
another run replaced that one in `status.run`, and can be removed then.

## Pinned images

The controller upgrades nodes to images by digest. The Cluster reconciler resolves each image of
the Cluster's `spec.images` once and pins the digest in its `status.images`; a reference by
digest pins that digest. The controller reads the images, computes the root hashes it compares and upgrades
to, by the pinned digests:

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

The controller reads each tag again every `--observe-interval`. A tag that names another digest
later does not move the nodes: the pin stays, the Cluster's `ImagesPinned` condition turns
`False` with reason `TagMoved`, and the Cluster gets a `TagMoved` warning event:

```text
$ kubectl get cluster site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="ImagesPinned")].message}'
the tag registry.site.local/chalkos/node-metal:v1 of the image node-metal names sha256:9b2e4c7a1d05 now; the nodes keep sha256:3f1c9e8b2a47; annotate the Cluster with fleet.chalkos.dev/resolve-images to pin the new digests
```

To move the nodes to the digest the tag names now, annotate the Cluster with
`fleet.chalkos.dev/resolve-images`. The controller resolves every image again and pins what each
reference names now. The annotation stays until every image is pinned, so an image whose registry
does not answer is tried again every `--retry-interval`. Once all are pinned, the controller
records an `ImagesResolved` event and removes the annotation. The new pins change the nodes'
desired root hashes, and the next decision starts an upgrade:

```text
$ kubectl annotate cluster site -n fleet-site fleet.chalkos.dev/resolve-images=
cluster.fleet.chalkos.dev/site annotated
$ kubectl events -n fleet-site --for cluster.fleet.chalkos.dev/site
LAST SEEN   TYPE      REASON           OBJECT         MESSAGE
40m         Warning   TagMoved         Cluster/site   the tag registry.site.local/chalkos/node-metal:v1 of the image node-metal names sha256:9b2e4c7a1d05 now; …
3s          Normal    ImagesResolved   Cluster/site   resolved the images again: node-metal sha256:9b2e4c7a1d05
```

A change of an image's reference in `spec.images` pins the new reference at once, without the
annotation.

Until every image of the Cluster is pinned, as before the controller first reached the registry or
after a reference changed to one it cannot read, `ImagesPinned` is `False` with reason
`ImagesUnread`. The Cluster then sets `Progressing=False` with reason `ImagesNotPinned`, and the
controller starts no run of it. A run that goes on is not stopped.

## Handing a cluster between chalkctl and the controller

chalkctl run from cluster document files and a secrets file takes its own run lock in its run
directory, not the cluster's Lease, and keeps its run record there, not in `status.run`. The two
executors meet only on the nodes, through the fencing tokens: whichever took the newer token
wins, and the other one's next change is refused. If chalkctl takes over a cluster whose
controller run goes on, that run ends `Fenced`, and after `--run-retry` the controller resumes it
under a newer token, which fences chalkctl out in turn. Pause the cluster first.

To work on a cluster with chalkctl:

1. Pause the Cluster and wait until its run is no longer `Running`:

   ```sh
   kubectl patch cluster site -n fleet-site --type merge -p '{"spec":{"paused":true}}'
   kubectl wait cluster site -n fleet-site --for=jsonpath='{.status.run.state}'=Stopped --timeout=30m
   ```

   A cluster whose last run had ended, or that has no run record, has nothing to wait for.

2. Take the secrets file out of the store, and run chalkctl with it and with cluster documents
   that describe the same cluster:

   ```sh
   kubectl get secret site-secrets -n fleet-site -o json > site-secrets.json
   jq -r '.data["secrets.json"] | @base64d' site-secrets.json > secrets.json
   ```

   `site-secrets.json` keeps the Secret's `resourceVersion`, which the write-back below checks.

   Both files hold the cluster CA's key. Delete them with `shred -u secrets.json site-secrets.json`
   once the store has them back.

To hand the cluster back:

1. Write what chalkctl changed into the objects. The controller delivers the config its
   MachineConfigs give and upgrades to the images its Cluster pins, so a change made with chalkctl
   alone is undone by the next run.
2. If chalkctl changed the secrets file, as a bring-up, a revocation or a certificate renewal
   does, write it back into the store:

   ```sh
   jq --arg s "$(base64 -w0 secrets.json)" '.data["secrets.json"] = $s' site-secrets.json \
     | kubectl replace -f -
   ```

   The controller may have written the store in the meantime, as when it synced the materials
   of a new image. `kubectl replace` sends the exported `resourceVersion`, so the API
   server refuses the write with a conflict if the store changed. Then export the store again,
   bring chalkctl's changes into the new copy, and replace it from there.

   A store left behind shows as `Ready=False` with reason `SecretsBehind` on the Machines whose
   nodes hold a newer trust generation.
3. Decide about the controller's stopped run. When the desired state did not change and every
   node the controller reaches runs its desired image and config, the controller takes the
   stopped run as done once the pause ends, and resumes nothing. It does so only after it read
   each node after the run stopped, and once no config trial of the run is open, since a resume
   confirms such a trial. The Cluster's `Progressing` condition says so:

   ```text
   run site-20261208-42 is unfinished (Stopped), but every node the controller reaches runs its desired image and config, so the controller takes it as done
   ```

   When some node still runs another image or config, the controller resumes the run as soon as
   the pause ends. To have it plan afresh from what the nodes run now instead, mark the run
   abandoned:

   ```sh
   kubectl annotate cluster site -n fleet-site fleet.chalkos.dev/abandon-run=site-20261208-42
   ```

4. Unpause:

   ```sh
   kubectl patch cluster site -n fleet-site --type merge -p '{"spec":{"paused":false}}'
   ```

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `--run-lease-duration` | `1m` | How long the cluster's Lease holds after each renewal. The controller renews it every third of this, and tries a Lease another executor holds again every half of it. |
| `--run-retry` | `5m` | How long the controller waits before it resumes a run that failed, paused or was fenced out, or starts again a run that failed to start or was refused on a degraded cluster. |
| `--run-poll` | `3s` | How often a run looks at a node it waits for, such as one that reboots. |
| `--leader-elect` | `true` | Elect a leader among the controller's replicas, so that one of them acts. Turn it off only for local development. |
| `--observe-interval` | `2m` | How often the controller reads an installed node's status, looks at a cluster without a change, and reads the tags of its images. |
| `--metrics-bind-address` | `0` | The address of the controller-runtime metrics endpoint, served over plain HTTP, such as `:8080`. `0` turns it off. The Helm chart sets it from `metrics.port` when `metrics.enabled` is true. |
| `--health-probe-bind-address` | `:8081` | The address of the liveness and readiness probes, `/healthz` and `/readyz`. |
| `--version` | `false` | Print the controller's version and exit. |

Leader election is on by default, so one replica of the controller or several can run. The
run manager runs on the leader alone. Turn it off with `--leader-elect=false` only for local
development, with a single controller running: outside a cluster, the controller finds no
namespace for its leader Lease and does not start. The cluster's Lease keeps two replicas without
leader election from running one cluster at once, but their other reconcilers, such as installs,
would still race.

## What the controller does not do

- It delivers no config that adds an encrypted volume whose fallback is a password, as it has
  nobody to ask for one. Such a run fails at that node; deliver the config with chalkctl. A
  fallback to the node's recovery key works, as the controller derives the key from the secrets
  store.
- It does not start a run on a degraded cluster, as it gives no reason for `--allow-degraded`.
- It does not read `rollout.stopOnFailure`: a run stops at its first failed node.
- It does not change locked nodes or nodes it does not reach.
- It starts no rotation of a cluster's CAs or materials and no revocation by itself. An
  [Operation](operations.md) asks for one.
