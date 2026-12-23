---
title: "Operations"
description: "How to ask the chalkos controller to rotate a cluster's CA or materials, revoke or retire a name, remove a node, renew certificates, run a flavor's operation or hold a node for a disruption, and how Operations share a cluster with its runs"
---

# Operations

An Operation asks the controller for one change on one cluster that no drift starts: a rotation,
a change of the revocation lists, a node's removal, a renewal of node certificates, or an
operation of the cluster's flavor. These are the changes `chalkctl rotate`, `chalkctl node revoke`,
`chalkctl node remove`, `chalkctl node renew` and `chalkctl run` make, and the controller runs them
through the same chalkos SDK functions, under the cluster's [Lease](lease.md) and its fencing
token. This page describes each kind and how Operations share a cluster with its runs. Three pages
go deeper:

- [Finish guards](finish-guards.md): how a rotation waits before it drops the old value.
- [Stale outputs](stale-outputs.md): how the outputs of flavor operations are kept current.
- [Access](access.md#who-may-run-what): who may create which kind.

In short:

```sh
kubectl get cop -n chalkos                                   # every Operation: its cluster, what it does, phase
kubectl get cop site-ca-2026 -n chalkos -o yaml              # status.rotation, status.revocation, conditions
kubectl events -n chalkos --for operation.fleet.chalkos.dev/site-ca-2026
kubectl patch cop site-ca-2026 -n chalkos --type merge -p '{"spec":{"rotate":{"finishNow":true}}}'
kubectl delete cmach node4 -n chalkos --wait=false           # removes the node through node4-remove
```

The examples on this page use the namespace `chalkos` and the Cluster `site`, whose nodes are
`node1` to `node4`.

[Operations and maintenance jobs](course/operations-and-maintenance-jobs.md), a chapter of the
course, steps through a rotation that an Operation asks for while a run delivers a config.

## Asking for an Operation

An Operation names its cluster in `spec.clusterRef` and sets exactly one kind:

| Field | Kind | As chalkctl |
|---|---|---|
| `rotate: {target}` | `rotate` | `chalkctl rotate <cluster>/<target>` |
| `revoke: {name, reason}` | `revoke` | `chalkctl node revoke <name> --reason` |
| `revoke: {name, retire: true}` | `retire` | `chalkctl node revoke <name> --retire` |
| `unrevoke: {name}` | `unrevoke` | `chalkctl node unrevoke <name>` |
| `pruneRevoked: {}` | `prune-revoked` | `chalkctl node prune-revoked` |
| `remove: {name}` | `remove` | `chalkctl node remove <name>`; the controller creates it when a Machine is deleted |
| `renew: {nodes}` or `renew: {all: true}` | `renew` | `chalkctl node renew` |
| `disrupt: {name}` | `disrupt` | none; the controller creates it for a Machine's disrupt request |
| `run: {operation, args, outputs}` | `<flavor>/<operation>` | `chalkctl run <flavor> <operation>` |

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-node-issuer-2026-12, namespace: chalkos}
spec:
  clusterRef: {name: site}
  rotate: {target: node-issuer}
```

An Operation is one request. Its cluster and its request cannot change once it is created; the one
field that can is a rotation's `finishNow`. To ask again, create another Operation. The controller
runs each Operation once. The exception is a flavor operation whose outputs derive from the
cluster's materials, which it runs again when a rotation makes them stale; see
[Stale outputs](stale-outputs.md).

`cop` is the short name, and `kubectl get chalkos` lists Operations with the other kinds. The
`OPERATION` column says what each one does, and `STALE` whether a flavor operation's outputs are
stale:

```text
$ kubectl get cop -n chalkos
NAME                       CLUSTER   OPERATION                    PHASE       STALE   AGE
site-node-issuer-2026-12   site      rotate site/node-issuer      Running             12s
node2-disk-replaced        site      revoke node2 on site         Pending             3s
alice-kubeconfig           site      run k8s/kubeconfig on site   Succeeded   False   2d
```

### Phases

| Phase | Meaning |
|---|---|
| `Pending` | It waits to start: for the cluster's Lease, for an older Operation of the cluster, for a rotation the store records to end, or for its paused cluster to be unpaused. |
| `Running` | It holds the cluster's Lease and acts on the cluster's nodes. The job releases the Lease before it writes the end, so `Running` can outlast the hold for a moment; the Lease's holder says who acts on the cluster. |
| `Paused` | It holds nothing: a rotation waits at its finish guards, or a failed attempt waits to be tried again. On a paused cluster it stays `Paused` until the cluster is unpaused. |
| `Succeeded` | It is done. A flavor operation's outputs may still be refreshed. |
| `Failed` | It was refused, as a rotation of a target the cluster's images do not declare, and is not tried again. |

### Status

The controller writes what each Operation did into its status:

```yaml
status:
  operation: revoke node2 on site
  phase: Succeeded
  executor: controller/chalkos-controller-6d9f7-x2kq8/node2-disk-replaced
  fence: site/52
  started: "2026-12-09T09:14:00Z"
  finished: "2026-12-09T09:14:03Z"
  last: pushed to 4 of 4 nodes
  revocation:
    issuedBefore: "2026-12-09T09:14:01Z"
    trustFrom: 7
    trustTo: 8
    pushed: 4
  conditions:
    - type: Progressing
      status: "False"
      reason: Succeeded
      message: "certificates of node2 issued before 2026-12-09T09:14:01Z are revoked; trust generation 7 → 8, pushed to 4 nodes"
```

| Field | Meaning |
|---|---|
| `operation` | What it does, as `rotate site/ca` or `revoke node2 on site`. |
| `executor` | Who runs it: `controller/<pod>/<operation>`. The executor names the Operation's token on the nodes and the holder of the cluster's Lease. |
| `fence` | The fencing token it took last, `<cluster>/<generation>`. The token goes into the Cluster's `status.run.fence` as a run's does, and the run record stays. |
| `started`, `finished` | When it first started and when it ended. |
| `last` | The last line of its trail. The full trail goes to the controller's log with the key `operation`. |
| `retry` | The attempt that failed last, with its time and error, while the controller waits to try again. |
| `rotation`, `revocation`, `renewed`, `outputs`, `materials`, `expires`, `refreshed` | What the kind did, described in the sections below. |

The `Progressing` condition says why it stands where it does. It is `True` while the Operation is
`Pending` or `Running`, and `False` otherwise;
[Conditions](../reference/conditions.md#operation-progressing) lists its reasons. Every line
in the status, the Events and the log is redacted as a run's is: the value of each Secret
document of the cluster's nodes reads `<redacted>`.

### Events

```text
$ kubectl events -n chalkos --for operation.fleet.chalkos.dev/node2-disk-replaced
LAST SEEN   TYPE     REASON               OBJECT                          MESSAGE
40s         Normal   OperationStarted     Operation/node2-disk-replaced   revoke node2 on site: took the cluster's Lease
37s         Normal   OperationSucceeded   Operation/node2-disk-replaced   revoke node2 on site: certificates of node2 issued before 2026-12-09T09:14:01Z are revoked; trust generation 7 → 8, pushed to 4 nodes
```

[Events](../reference/events.md#operation) lists every event reason.

## Rotations

A rotation replaces a cluster's CA, its node issuer, or a material the cluster's images declare,
together with what the old value issued. `spec.rotate.target` takes the name `chalkctl rotate`
takes after `<cluster>/`:

| Target | What it replaces |
|---|---|
| `ca` | The cluster CA and the node issuer, and every node certificate |
| `node-issuer` | The node issuer, and every node certificate |
| a material or group | What the cluster's images declare, such as the Kubernetes flavor's `cas`, `serviceAccountKey` or `encryptionKey` |

chalkos's [Rotations](https://chalkos.dev/operate/rotations/#choose-what-to-rotate) says which target
to rotate when, and the Kubernetes flavor's
[Rotate the Kubernetes CAs and keys](https://k8s.chalkos.dev/k8s/rotate-kubernetes-cas/) describes
its targets.

A rotation runs through its phases, accept, switch, refresh and finish, as `chalkctl rotate` does:
under the cluster's token, after the cluster's pending revocations, over the cluster's nodes,
coordinators first. Every node confirms a phase before the next one starts. `status.rotation`
shows where it stands and which nodes it waits for:

```text
$ kubectl get cop site-node-issuer-2026-12 -n chalkos -o jsonpath='{.status.rotation}' | jq .
{
  "target": "site/node-issuer",
  "begun": "2026-12-09T10:14:02Z",
  "phase": "refresh",
  "applied": false,
  "waiting": ["node2: waiting for node2 to serve a certificate of the new node issuer"]
}
$ kubectl get cop -n chalkos
NAME                       CLUSTER   OPERATION                 PHASE       STALE   AGE
site-node-issuer-2026-12   site      rotate site/node-issuer   Succeeded           2m
```

`--operation-timeout` (10 minutes) bounds how long the rotation waits for one node to confirm a
phase, as `chalkctl rotate --timeout` does. A node that does not confirm in time stops the
attempt, and the controller tries again after `--run-retry`.

### The finish waits at guards

A rotation does not pause between phases. It runs from its begin through its refresh, and then its
finish waits while any of its guards holds, such as the old cluster CA's client certificates that
have not expired yet. At its guards the Operation turns `Paused` with reason `Guard` and releases
the cluster's Lease, so the cluster's runs go on while it waits:

```text
$ kubectl get cop site-ca-2026 -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
the finish waits for 1 guard: clientCertificates; set spec.rotate.finishNow to finish now
```

`spec.rotate.finishNow: true` passes the guards that may be passed, as
`chalkctl rotate --finish-now` does. Once the store records the rotation, it cannot be abandoned:
every failure sets `Paused` with reason `RetryWait`, and the controller steps the rotation again
after `--run-retry`. [Finish guards](finish-guards.md) describes the guards, `finishNow`, failures
and resumes.

## Outputs that go stale

A flavor operation that declares `derivesFrom` makes outputs from the cluster's materials, such as
the Kubernetes flavor's `kubeconfig`, whose client certificate the Kubernetes CA issues. A rotation
of those materials makes the outputs stale, and the controller runs the operation again into the
same outputs. The Operation's `Stale` condition and the `STALE` column show it;
[Stale outputs](stale-outputs.md) describes how.

## Revoking, retiring, unrevoking and pruning

The revocation lists refuse certificates by name on every node of the cluster. chalkos's
[Revoke a node's old certificates](https://chalkos.dev/operate/add-remove-nodes/#revoke-a-nodes-old-certificates)
describes them; the Operations change them as chalkctl's commands do:

- `revoke` sets a cutoff: every certificate of the name issued before it is refused. A certificate
  issued later passes, so a node reinstalled under the name is let in.
- `revoke` with `retire: true` retires the name: no certificate is ever issued for it again, and
  every certificate of it is refused. A retired name cannot be restored.
- `unrevoke` drops a name's cutoff, so its old certificates work again until they expire. It
  refuses a retired name and a name without a cutoff.
- `pruneRevoked` drops the cutoffs whose certificates have all expired.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: node2-disk-replaced, namespace: chalkos}
spec:
  clusterRef: {name: site}
  revoke: {name: node2, reason: "disk replaced; reinstalling"}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-retire-node7, namespace: chalkos}
spec:
  clusterRef: {name: site}
  revoke: {name: node7, retire: true}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-prune-2026-12, namespace: chalkos}
spec:
  clusterRef: {name: site}
  pruneRevoked: {}
```

Each one takes the cluster's token, runs the cluster's pending revocations, writes the lists into
the store, has the cluster's flavor take the revocation, and pushes the new trust to every node
that answers. The Cluster's `status.trust` shows the result:

```text
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.trust}' | jq '{generation, revoked, retired}'
{
  "generation": 9,
  "revoked": [{"name": "node2", "issuedBefore": "2026-12-09T09:14:01Z", "reason": "disk replaced; reinstalling"}],
  "retired": ["node7"]
}
```

A revoke's cutoff is the second after the first attempt started. The controller writes the cutoff
and the trust generation into `status.revocation` before it writes the store, and an attempt that
resumes writes that cutoff again, which changes nothing once the store holds it. A cutoff is
therefore never moved past a node reinstalled in the meantime. `status.revocation` also records
the generation after the change, how many nodes took the new trust in `pushed`, the nodes that did
not answer in `unreachable`, which get the lists with their next delivery, and for a prune the
names it dropped in `pruned`.

A node that refuses the push, a store that cannot be written, or a lost Lease is tried again after
`--run-retry`. A prune waits while revocations are pending, since it drops nothing until the flavor
took them.

### Pending revocations

A flavor can take part in a revocation, as the Kubernetes flavor does for a retired name. When its
revoke phase fails, `status.revocation.pending` is `true`, and the revocation stays pending until a
later run, Operation or [maintenance job](maintenance-jobs.md#pending-revocations) runs it.

### What a cutoff does not reach

A cutoff reaches what chalkd checks. Software of the flavor may keep accepting a node's old
credentials: the Kubernetes API server accepts a kubelet client certificate until it expires,
whatever its cutoff, as
[A cutoff leaves the kubelet's client certificates valid](https://k8s.chalkos.dev/how-it-works/certificates/#a-cutoff-leaves-the-kubelets-client-certificates-valid)
describes. For a node that may be compromised, retire its name, or rotate the flavor's CAs.

## Removing a node

To remove a node, delete its Machine. For a machine a pool lists inline, remove its entry from the
pool's `machines`, and the pool deletes the Machine. The controller then runs the remove phase of
the cluster's flavor about the node and retires its name, as `chalkctl node remove` does:

```text
$ kubectl delete cmach node4 -n chalkos --wait=false
machine.fleet.chalkos.dev "node4" deleted
$ kubectl get cmach node4 -n chalkos
NAME    CLUSTER   POOL      ADDRESS        PHASE      UP-TO-DATE   AGE
node4   site      servers   192.168.1.14   Removing   True         41d
$ kubectl get cop node4-remove -n chalkos
NAME           CLUSTER   OPERATION                PHASE       STALE   AGE
node4-remove   site      remove node4 from site   Succeeded           38s
$ kubectl get cmach node4 -n chalkos
Error from server (NotFound): machines.fleet.chalkos.dev "node4" not found
```

The controller puts the finalizer `fleet.chalkos.dev/remove` on every Machine whose node is
installed, and on a Machine it installs before it sends the install, which gives the node a
certificate of its name. When such a Machine is deleted, the finalizer holds it, its phase turns
`Removing`, and the controller creates the Operation `<machine>-remove`:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata:
  name: node4-remove
  namespace: chalkos
  labels:
    fleet.chalkos.dev/machine: node4
    fleet.chalkos.dev/machine-uid: 6f1c2a9e-3b7d-4e52-9a41-0c8d5e7f2b13
    fleet.chalkos.dev/created-by: chalkos-controller
  ownerReferences: [{apiVersion: fleet.chalkos.dev/v1alpha1, kind: Cluster, name: site, …}]
spec:
  clusterRef: {name: site}
  remove: {name: node4}
```

The Machine stays a node of its cluster until the finalizer goes, so the remove phase sees the
node and its role, as it does with chalkctl, which removes a node before its document goes. The
remove phase runs under an ID of the Operation, so chalkd repeats no action of it that already
answered. Once the Operation succeeds, the controller drops the finalizer and the Machine goes. A
Machine whose node never got an install holds no certificate and goes at once. The Operation
carries the Machine's UID in the label `fleet.chalkos.dev/machine-uid`. An ended `<machine>-remove`
of an earlier Machine of the same name, as one of another Cluster, removed nothing of this
Machine: the controller deletes it and creates its own. It deletes no other Operation of that
name, such as one that has not ended or one that is not a remove or retire it made for a
Machine; the Machine waits with the reason `RemoveNameTaken` until the name is free.

A Machine deleted after its install was sent, but before the controller read its node as
installed, as while the node reboots into the install, gets a `revoke` Operation with
`retire: true` as its `<machine>-remove` instead. It retires the name without the remove phase,
since the node never ran in the cluster. Its disk may hold a certificate of the name, which the
retired name makes worthless.

The Machine's `Ready` condition says why it waits, with the reason `StillListed`, `Removing`,
`RemoveFailed` or `RemoveNameTaken`; [Conditions](../reference/conditions.md#machine-ready)
describes them.

A deleted MachinePool takes its Machines with it, and each removes its node as above. This holds
for a foreground deletion too, such as `kubectl delete --cascade=foreground` or an Argo CD prune:
the pool still lists its machines while it waits for its Machines, and the controller removes
them anyway. It creates no Machine for a pool that is being deleted.

A remove phase that fails retires nothing, and the controller tries it again after `--run-retry`.
The Operation fails, with reason `RemoveFailed` on the Machine, when it is refused. To give up on a
remove phase that keeps failing, delete `<machine>-remove`, create a `revoke` Operation with
`retire: true` for the name, and remove the finalizer from the Machine by hand.

A Machine whose Cluster is gone goes at once, with a `NameNotRetired` warning event: no store is
left to retire its name in. A new Cluster of the same name has a new CA, which the old
certificates do not reach.

## Disrupting a node

A disrupt request on a Machine asks the controller to hold the node while its infrastructure
interrupts it in place, as for a firmware update or a host's maintenance, and to release the node
once the request clears. A user sets `fleet.chalkos.dev/disrupt`, a class renders
`fleet.chalkos.dev/disrupt-requested`. [Replacing and disrupting machines](disruptions.md#how-a-disruption-runs)
describes the handshake, with a transcript, and what happens when it does not go as asked.

For an installed node, the controller runs the disruption as the Operation `<machine>-disrupt`,
labelled and owned as a remove Operation is:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata:
  name: node4-disrupt
  namespace: chalkos
  labels:
    fleet.chalkos.dev/machine: node4
    fleet.chalkos.dev/created-by: chalkos-controller
  ownerReferences: [{apiVersion: fleet.chalkos.dev/v1alpha1, kind: Cluster, name: site, …}]
spec:
  clusterRef: {name: site}
  disrupt: {name: node4}
```

The Operation queues for the cluster's Lease like any other, holds the node with the flavor's
`beforeReboot` gates and actions, and sets the Machine's `Disruption` condition `Approved`. It
keeps the Lease until the request clears, then waits for the node to come back healthy in any boot,
passes its `ready` gates and runs the `afterReboot` actions:

```text
$ kubectl get events -n prod --sort-by .lastTimestamp \
    --field-selector involvedObject.name=prod-workers-94255-disrupt
LAST SEEN   TYPE     REASON               OBJECT                                 MESSAGE
6m23s       Normal   OperationStarted     operation/prod-workers-94255-disrupt   disrupt prod-workers-94255 on prod: took the cluster's Lease
4m2s        Normal   OperationSucceeded   operation/prod-workers-94255-disrupt   disrupt prod-workers-94255 on prod: the node came back and was released
```

The run's record lives in the Operation's `status.disruption.record`, with the `approved` and
`returned` times beside it, so the Cluster's own record in `status.run` keeps its last run. The
token the disruption takes goes into the Cluster's record too, and the cluster's next run takes a
token above it. A controller that restarts resumes the recorded run: a node held before the
restart is not held again, and a node handed over waits for the same request to clear.

A hold that fails, such as a quorum gate that denies it, is tried again after `--run-retry`, as
any failed attempt is. A `disrupt` Operation made by hand, for a Machine without a request, fails:
the request is what the infrastructure clears, so the Operation would approve nothing. A new
request after a finished disruption deletes the old Operation, and the controller creates a new
one.

## Renewing node certificates

The controller renews due node certificates by itself, in deliveries, upgrades and the
[maintenance job](maintenance-jobs.md#node-certificates) `renew`. A `renew` Operation renews
certificates now: of the nodes it names, or of every node, as after a
rotation of the node issuer.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-renew-all, namespace: chalkos}
spec:
  clusterRef: {name: site}
  renew: {all: true}
```

```text
$ kubectl get cop site-renew-all -n chalkos -o jsonpath='{.status.renewed} {.status.last}{"\n"}'
["node1","node2","node3","node4"] node4 serves a new node certificate; it expires 2027-12-09T11:02:40Z
```

`status.renewed` lists the nodes renewed so far. A node that fails is tried again after
`--run-retry`, and the nodes already renewed are left out. The Operation fails for a node that is
not part of the cluster, for a cluster whose documents list a retired name, and for a cluster
whose nodes renew their certificates themselves, as the Kubernetes flavor's do. The maintenance job
leaves such clusters alone too.

A node whose certificate has expired needs `chalkctl node renew`, as
[Maintenance jobs](maintenance-jobs.md#node-certificates) describes.

## Flavor operations

`spec.run` runs an operation that the descriptor of the cluster's images declares, as
`chalkctl run` does. `operation` is `<flavor>/<operation>`, `args` holds its arguments by name,
those left out taking their defaults, and `outputs` says where each output goes:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: alice-kubeconfig, namespace: chalkos}
spec:
  clusterRef: {name: site}
  run:
    operation: k8s/kubeconfig
    args: {user: alice, validity: 8h}
    outputs:
      kubeconfig: {secret: {name: alice-kubeconfig}}
```

```text
$ kubectl get secret alice-kubeconfig -n chalkos -o jsonpath='{.data.kubeconfig}' | base64 -d > alice.kubeconfig
```

`outputs` maps every output the operation declares, and no other:

- `{secret: {name}}` writes the output into that Secret under the output's name. The Secret has
  the type `fleet.chalkos.dev/operation-output`, and the Operation owns it, so deleting the
  Operation deletes it. A Secret of that name that the Operation does not own is left alone, and
  the Operation fails.
- `{status: {}}` writes the output into `status.outputs.<name>.value`, up to 32 KiB.

An output of the type `credential`, such as a kubeconfig, goes to a Secret alone. The controller
checks the mapping before anything runs, and refuses an operation the cluster's images do not
declare. An operation that calls a hook that writes takes the cluster's token first.

Reading the Secret needs `get` on Secrets of the namespace, which the Operation does not grant.
Give it to whoever asked for the output.

An operation that fails after it started is not run again, since its hooks may have acted: the
Operation fails, and running it again means creating another. A refresh of stale outputs is the
exception, described in [Stale outputs](stale-outputs.md).

## How Operations and runs share a cluster

An Operation runs under its cluster's Lease, `chalkos-cluster-<cluster>`, the Lease the cluster's
runs take, and holds the Lease only while it acts. Operations go before runs:

- While an Operation of the cluster waits for the Lease or holds it, the Cluster's run stops at
  its next safe point, and no run starts. The Cluster's `Progressing` condition has reason
  `OperationQueued`:

  ```text
  $ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")]}' | jq .
  {
    "type": "Progressing",
    "status": "True",
    "reason": "OperationQueued",
    "message": "Operation node2-disk-replaced waits for the cluster's Lease: the run stops at its next safe point",
    …
  }
  ```

- Among a cluster's Operations, the oldest that wants the Lease goes first, by creation time and
  then name. The others wait `Pending` with reason `Queued`.
- While the cluster's run or another executor holds the Lease, the Operation waits `Pending` with
  reason `LeaseHeld`, and tries again every half of `--run-lease-duration`.
- An Operation at its finish guards, or waiting to retry, is `Paused` and holds nothing, so the
  cluster's runs go on. The run the Operation stopped resumes after it.

While a cluster is [paused](pause.md), no Operation of it starts: an Operation stays `Pending`, or
`Paused` at a rotation's guards or while it waits to retry, with the reason `ClusterPaused`. The
job that holds the Lease when the pause begins goes on until it ends, and nothing of its Operation
starts after it until the unpause. Once the cluster is unpaused, the Operations that waited go
before the cluster's runs, oldest first.

An Operation whose `clusterRef` names no Cluster of the namespace waits `Pending` with reason
`ClusterUnknown`, and one whose cluster's store cannot be read with reason `NoSecrets`.

## History

Operations stay after they end, so their status records what was done. The controller deletes
none an operator created; delete them once their record is no longer needed. Deleting a `run`
Operation deletes its output Secrets.

The controller deletes the Operations it created itself, labelled
`fleet.chalkos.dev/created-by: chalkos-controller`, `--operation-history` (7 days) after they
finished. These are the `<machine>-remove` and `<machine>-disrupt` Operations. They are owned by their Cluster, so
deleting the Cluster deletes them too.
