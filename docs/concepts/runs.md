---
title: "Runs"
description: "When the chalkos controller delivers config, upgrades images and brings a cluster up, why a drifting cluster waits, and where the controller records each run"
---

# Runs

The controller changes a cluster's installed nodes in runs, the same runs that `chalkctl upgrade`
and `chalkctl config apply` make: it plans a run, takes a fencing token over the cluster's nodes,
and takes the nodes through the run with chalkos's SDK. This page describes when the controller
starts a run, why it waits, and where it records the run. chalkos's
[Runs, fencing and resuming](https://chalkos.dev/operate/runs/) explains runs, records and fencing
tokens in general.

Four pages go deeper:

- [Lease](lease.md): the lock a run holds, and what a controller restart does to a run.
- [Pause](pause.md): stopping a cluster's runs, and handing the cluster to chalkctl.
- [Pinned images](pinned-images.md): the digests the controller upgrades to.
- [Maintenance jobs](maintenance-jobs.md): pending revocations and certificate renewals.

In short:

```sh
kubectl get cluster site -n chalkos                       # the RUN column: the last run's state
kubectl get cluster site -n chalkos -o yaml               # status.run and the Progressing condition
kubectl get cmach -n chalkos                              # Updating while a run changes a node
kubectl events -n chalkos --for cluster.fleet.chalkos.dev/site
kubectl patch cluster site -n chalkos --type merge -p '{"spec":{"paused":true}}'
```

[Runs and the Lease](course/runs-and-the-lease.md), a chapter of the course, steps through the run
that delivers a changed config to three nodes.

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

With none of these to do, the controller runs a [maintenance job](maintenance-jobs.md): the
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

A cluster has at most one run at a time, under the cluster's [Lease](lease.md). The run takes its
rollout from the Cluster's and the pools' `rollout`: the smallest `maxUnavailable` of the nodes it changes, the shortest `trial` when
every one of those nodes has one, and `allowDisruption` when all of them allow it. An upgrade
takes no trial.

The Cluster's `Progressing` condition says what the controller decided and why. It is `True` while
a run changes the cluster's nodes, or is being stopped, and `False` otherwise:

```text
$ kubectl get cluster site -n chalkos
NAME   FLAVOR   READY   PAUSED   RUN       AGE
site   k8s      True    false    Running   3d
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")]}' | jq .
{
  "type": "Progressing",
  "status": "True",
  "reason": "ConfigDrift",
  "message": "delivering config: node2 runs another config than the desired one; node3 not reached and left out",
  "observedGeneration": 4,
  "lastTransitionTime": "2026-12-08T10:14:02Z"
}
```

[Conditions](../reference/conditions.md#cluster-progressing) lists every reason of `Progressing`.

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
  last saved, or after the start failed, and then resumes the run or starts it again. The message
  names the time, in UTC. A run that failed to start is tried again at once when the Cluster's
  spec changes:

  ```text
  run site-20261208-42 failed; the controller resumes it at 2026-12-08T10:19:14Z
  the run failed to start: the images node-metal are pinned to no digest; the controller tries again at 2026-12-08T10:20:02Z, or once the Cluster's spec changes
  ```

- A gate of the flavor refuses to disrupt the cluster, as when the only router of a cluster would
  reboot. The run fails to start, and the message says how to allow it:

  ```text
  the run failed to start: no other router carries the routes while router reboots; set spec.rollout.allowDisruption on the Cluster, and on a MachinePool of the nodes that sets a rollout, to go ahead; the controller tries again at 2026-12-10T17:21:57Z, or once the Cluster's spec changes
  ```

  Set `spec.rollout.allowDisruption: true` on the Cluster. A MachinePool with a `rollout` of its
  own allows disruption only where it sets `allowDisruption` too. The change of the Cluster's spec
  starts the run at once.

- The cluster's health is not OK. The controller does not start a run on a degraded cluster, as
  `chalkctl` does not without `--allow-degraded`, and it has no way to give that flag. It sets
  `Degraded` and tries again after `--run-retry`. A run that becomes degraded part way pauses at its
  next safe point, waits for the health to settle for up to 30 minutes, and then stops `Paused`;
  the controller resumes it after `--run-retry`:

  ```text
  run site-20261208-42 paused: the cluster's health says Degraded (etcd: 1 of 3 members unhealthy); the controller resumes it at 2026-12-08T10:18:42Z
  ```

- The last delivery rolled back. A trial that nothing confirmed rolls the node back to the config
  from before, and the run ends `RolledBack`. Delivering the same config again would roll back the
  same way, so the controller waits for a change of the desired config.
- A run just succeeded. A drift the controller read before the run ended may be one the run
  removed, so it starts no other run of the same target until it read each drifting node again.
- An unfinished run of the controller planned from another target left a trial open. A fresh run
  refuses a node with an open trial, so the controller waits for the trial's deadline, after which
  the node rolls back by itself (`TrialWait`).
- The cluster is [paused](pause.md) (`Paused`), an [Operation](operations.md) of the cluster
  waits for its Lease (`OperationQueued`), another executor holds the [Lease](lease.md)
  (`LeaseHeld`), or an image is not [pinned](pinned-images.md) to a digest yet
  (`ImagesNotPinned`).
- `status.run` holds an unfinished run of another executor (`ForeignRun`), as
  [Runs of another executor](#runs-of-another-executor) describes.
- `status.run` holds an unfinished run of an older controller (`NotResumable`), as
  [Runs of an older controller](#runs-of-an-older-controller) describes.

## How a run stops

A run stops only at a safe point: between waves, or where a node waits with nothing in flight. A
node that reboots finishes its boot first, and a config on trial stays on trial and rolls back at
its deadline unless a later run confirms it. A [pause](pause.md) and a queued
[Operation](operations.md) ask the run to stop at its next safe point, and the run ends `Stopped`.

A change of the desired state while a run goes on, such as an edited MachineConfig, a new image
in the Cluster, or a node locked or unlocked, changes the cluster's target. The controller asks the
run to stop at its next safe point (`SpecChanged`), and then plans a new run from what the nodes
run. The stopped run is not resumed, as its plan was made for the old target.

## Where is a run recorded?

The controller records each run in four places: the Cluster's `status.run`, each changed Machine's
`status.update` and phase, Events of the Cluster, and its own log.

### Cluster.status.run

`status.run` is the record of the cluster's last run. It holds a summary for kubectl and, in
`record`, the engine's full run record, which a resume continues from:

```text
$ kubectl get cluster site -n chalkos -o yaml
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
      apiVersion: engine.chalkos.dev/v1alpha2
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
$ kubectl get cmach -n chalkos
NAME    CLUSTER   POOL      ADDRESS        PHASE      UP-TO-DATE   AGE
node1   site      servers   192.168.1.11   Running    True         3d
node2   site      servers   192.168.1.12   Updating   False        3d
node3   site      servers   192.168.1.13   Running    False        3d
$ kubectl get cmach node2 -n chalkos -o jsonpath='{.status.update}' | jq .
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
$ kubectl events -n chalkos --for cluster.fleet.chalkos.dev/site
LAST SEEN   TYPE      REASON          OBJECT         MESSAGE
3h          Normal    RunStarted      Cluster/site   upgrade of 3 nodes
3h          Normal    RunSucceeded    Cluster/site   run site-20261208-41 succeeded
12m         Normal    RunStarted      Cluster/site   deliver of 2 nodes
5m          Normal    RunStopped      Cluster/site   run site-20261208-42 stopped at a safe point (requested)
2m          Normal    RunResumed      Cluster/site   resuming run site-20261208-42 (deliver) of 2 nodes
10s         Normal    RunSucceeded    Cluster/site   run site-20261208-42 succeeded
```

[Events](../reference/events.md#cluster) lists every event reason.

### The trail in the log

The full trail, every line the run prints, goes to the controller's log with the key `cluster`.
`status.run.last` holds only the last line, and `record.trail.entries` the count:

```text
$ kubectl logs -n chalkos-system deploy/chalkos-controller | grep '"cluster":"chalkos/site"'
{"level":"info","ts":"2026-12-08T10:14:04Z","msg":"node1: delivering config d2935c0e4b1a on trial until 2026-12-08T10:24:04Z","cluster":"chalkos/site"}
{"level":"info","ts":"2026-12-08T10:14:30Z","msg":"node1 keeps config d2935c0e4b1a: the trial is confirmed","cluster":"chalkos/site"}
{"level":"info","ts":"2026-12-08T10:14:31Z","msg":"node2: delivering config d2935c0e4b1a on trial until 2026-12-08T10:24:31Z","cluster":"chalkos/site"}
```

The log lines are redacted like the record. The log is the only copy of the full trail, so keep
the controller's logs as long as a run's history matters.

## Runs of another executor

The controller resumes only its own runs, whose executor starts with `controller/`. An unfinished
run in `status.run` of another executor is neither resumed nor replaced. Such a run comes from an
executor that keeps its record in `status.run` through the chalkos SDK. chalkctl keeps its record
in its run directory, so no run of chalkctl appears in `status.run`. The controller sets
`ForeignRun` and runs nothing on the cluster:

```text
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
run site-20261208-44 of site-tool/alice@x1 is unfinished (Failed); the controller starts no run until it is finished with chalkctl or marked abandoned
```

The message names chalkctl whoever the executor is. Finish the run with the executor that started
it, or mark it abandoned with the annotation
`fleet.chalkos.dev/abandon-run` on the Cluster, whose value is the run's ID:

```sh
kubectl annotate cluster site -n chalkos fleet.chalkos.dev/abandon-run=site-20261208-44
```

The controller then treats that run as over and plans a new one from what the nodes run. The
annotation works on the controller's own runs too: an abandoned run of the controller is not
resumed after a pause or a failure. The annotation names one run, so it does nothing once
another run replaced that one in `status.run`, and can be removed then.

## Runs of an older controller

A controller up to v0.8.0 did not record the orchestration policy its runs followed. The
controller reads the records of such runs and takes its next token above theirs, but it does not
resume a run without knowing the policy it began under. An unfinished one of the current target
sets `NotResumable`, unless every node already runs its desired image and config:

```text
run site-20261208-42 is unfinished (Stopped) and cannot be resumed, as an older controller recorded it without its orchestration policy; the controller starts no run until it is marked abandoned
```

When the message says that the run may still hold a node, release what the flavor's hooks left on
it first, such as a cordon. Then mark the run abandoned:

```sh
kubectl annotate cluster site -n chalkos fleet.chalkos.dev/abandon-run=site-20261208-42
```

A disrupt [Operation](operations.md) that was under way is not resumed either, so let it finish
before you upgrade the controller.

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
