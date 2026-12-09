---
title: "Operations: rotations, revocation, removal and flavor operations"
description: "How to ask the chalkos controller to rotate a cluster's CA or materials, revoke or retire a name, remove a node, renew certificates or run a flavor's operation, and how it runs them next to the cluster's runs"
---

# Operations

An Operation asks the controller for one change on one cluster that no drift starts: a rotation,
a change of the revocation lists, a node's removal, a renewal of node certificates, or an
operation of the cluster's flavor. These are the changes `chalkctl rotate`, `chalkctl node revoke`,
`chalkctl node remove`, `chalkctl node renew` and `chalkctl run` make, and the controller runs them
through the same chalkos SDK functions, under the cluster's Lease and its fencing token. This page
describes each kind, how a rotation waits at its finish, how the outputs of flavor operations are
kept current, who may create which kind, and how Operations share a cluster with its runs.

In short:

```sh
kubectl get cop -n fleet-site                                   # every Operation: its cluster, what it does, phase
kubectl get cop site-ca-2026 -n fleet-site -o yaml              # status.rotation, status.revocation, conditions
kubectl events -n fleet-site --for operation.fleet.chalkos.dev/site-ca-2026
kubectl patch cop site-ca-2026 -n fleet-site --type merge -p '{"spec":{"rotate":{"finishNow":true}}}'
kubectl delete cmach node4 -n fleet-site --wait=false           # removes the node through node4-remove
```

The examples on this page use the namespace `fleet-site` and the Cluster `site`, whose nodes are
`node1` to `node4`.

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
| `run: {operation, args, outputs}` | `<flavor>/<operation>` | `chalkctl run <flavor> <operation>` |

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-node-issuer-2026-12, namespace: fleet-site}
spec:
  clusterRef: {name: site}
  rotate: {target: node-issuer}
```

An Operation is one request. Its cluster and its request cannot change once it is created; the one
field that can is a rotation's `finishNow`. To ask again, create another Operation. The controller
runs each Operation once. The exception is a flavor operation whose outputs derive from the
cluster's materials, which it runs again when a rotation makes them stale; see
[Outputs that go stale](#outputs-that-go-stale).

`cop` is the short name, and `kubectl get chalkos` lists Operations with the other kinds. The
`OPERATION` column says what each one does, and `STALE` whether a flavor operation's outputs are
stale:

```text
$ kubectl get cop -n fleet-site
NAME                       CLUSTER   OPERATION                    PHASE       STALE   AGE
site-node-issuer-2026-12   site      rotate site/node-issuer      Running             12s
node2-disk-replaced        site      revoke node2 on site         Pending             3s
alice-kubeconfig           site      run k8s/kubeconfig on site   Succeeded   False   2d
```

### Phases

| Phase | Meaning |
|---|---|
| `Pending` | It waits to start: for the cluster's Lease, for an older Operation of the cluster, for a rotation the store records to end, or for its paused cluster to be unpaused. |
| `Running` | It holds the cluster's Lease and acts on the cluster's nodes. |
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
`Pending` or `Running`, and `False` otherwise; [Reasons](#reasons) lists its reasons. Every line
in the status, the Events and the log is redacted as a run's is: the value of each Secret
document of the cluster's nodes reads `<redacted>`.

### Events

```text
$ kubectl events -n fleet-site --for operation.fleet.chalkos.dev/node2-disk-replaced
LAST SEEN   TYPE     REASON               OBJECT                          MESSAGE
40s         Normal   OperationStarted     Operation/node2-disk-replaced   revoke node2 on site: took the cluster's Lease
37s         Normal   OperationSucceeded   Operation/node2-disk-replaced   revoke node2 on site: certificates of node2 issued before 2026-12-09T09:14:01Z are revoked; trust generation 7 → 8, pushed to 4 nodes
```

| Reason | Type | Meaning |
|---|---|---|
| `OperationStarted` | Normal | The Operation took the cluster's Lease. |
| `OperationSucceeded` | Normal | It is done. |
| `OperationPaused` | Normal | A rotation stopped at its finish guards and released the Lease. |
| `OperationRetrying` | Warning | An attempt failed; the controller tries again after `--run-retry`. |
| `OperationFailed` | Warning | It was refused and ends. |
| `GuardWaiting` | Normal | A rotation's finish waits for guards it did not wait for before. |
| `GuardOverdue` | Warning | A guard has held longer than the flavor expects. |
| `GuardPassed` | Normal | Guards that held the finish passed. |
| `OutputsStale` | Normal | A rotation made a flavor operation's outputs stale; the controller runs it again. |
| `OutputsRefreshed` | Normal | The controller ran the operation again, and its outputs are current. |
| `RefreshFailed` | Warning | Running it again failed. |

## Rotations

A rotation replaces a cluster's CA, its node issuer, or a material the cluster's images declare,
together with what the old value issued. `spec.rotate.target` takes the name `chalkctl rotate`
takes after `<cluster>/`:

| Target | What it replaces |
|---|---|
| `ca` | The cluster CA and the node issuer, and every node certificate |
| `node-issuer` | The node issuer, and every node certificate |
| a material or group | What the cluster's images declare, such as the Kubernetes flavor's `cas`, `serviceAccountKey` or `encryptionKey` |

chalkos's [Manage access and certificates](https://chalkos.dev/operate/access/) says which target
to rotate when, and the Kubernetes flavor's
[Rotate the Kubernetes CAs and keys](https://k8s.chalkos.dev/k8s/rotate-kubernetes-cas/) describes
its targets.

A rotation runs through its phases, accept, switch, refresh and finish, as `chalkctl rotate` does:
under the cluster's token, after the cluster's pending revocations, over the cluster's nodes,
coordinators first. Every node confirms a phase before the next one starts. `status.rotation`
shows where it stands and which nodes it waits for:

```text
$ kubectl get cop site-node-issuer-2026-12 -n fleet-site -o jsonpath='{.status.rotation}' | jq .
{
  "target": "site/node-issuer",
  "begun": "2026-12-09T10:14:02Z",
  "phase": "refresh",
  "applied": false,
  "waiting": ["node2: waiting for node2 to serve a certificate of the new node issuer"]
}
$ kubectl get cop -n fleet-site
NAME                       CLUSTER   OPERATION                 PHASE       STALE   AGE
site-node-issuer-2026-12   site      rotate site/node-issuer   Succeeded           2m
```

`--operation-timeout` (10 minutes) bounds how long the rotation waits for one node to confirm a
phase, as `chalkctl rotate --timeout` does. A node that does not confirm in time stops the
attempt, and the controller tries again after `--run-retry`.

### The finish waits at guards

A rotation does not pause between phases. It runs from its begin through its refresh, and then its
finish waits while any of its guards holds. A guard is a condition that must be true before the old
value can go:

| Kind | Passes | Examples |
|---|---|---|
| `Time` | By itself, at `until` | `clientCertificates`: the old cluster CA's client certificates have expired; `finishAfter`: the time a descriptor declares after the switch |
| `Hook` | When the flavor's read hook answers OK | The Kubernetes flavor's `podsTrustCA` and `tokensCurrent` |
| `Outputs` | When every tracked output derived from the rotated materials is current again | `outputs`; see [Outputs that go stale](#outputs-that-go-stale) |

At its guards the Operation turns `Paused` with reason `Guard`, and releases the cluster's Lease,
so the cluster's runs go on while it waits. `status.rotation.guards` lists the guards and
`status.rotation.asked` when the controller last asked them:

```text
$ kubectl get cop site-ca-2026 -n fleet-site -o jsonpath='{.status.rotation}' | jq '{phase, applied, guards}'
{
  "phase": "refresh",
  "applied": true,
  "guards": [
    {
      "kind": "Time",
      "name": "clientCertificates",
      "overridable": true,
      "until": "2027-12-09T10:16:31Z",
      "reason": "the finish waits until 2027-12-09T10:16:31Z, when the last client certificate of the old cluster CA expires (longest certificate lifetime 8760h0m0s)"
    }
  ]
}
$ kubectl get cop site-ca-2026 -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
the finish waits for 1 guard: clientCertificates; set spec.rotate.finishNow to finish now
```

The controller steps the rotation again at the earliest `until` of a Time guard, and a minute after
it last asked for every other guard. Each time, the Operation wants the Lease again, so it queues
ahead of the cluster's runs while it asks. A Hook guard records the hook's last answer in
`answer`, such as `DENIED NEEDS_RESTART`. A guard with an expected duration that has held longer
than that is marked `overdue: true`, the reason turns `GuardOverdue`, and the Operation gets a
`GuardOverdue` warning event. The Outputs guard has no expected duration.

### finishNow

`spec.rotate.finishNow: true` passes every guard marked `overridable`, as
`chalkctl rotate --finish-now` does. Set it after a leak of the old value's key, or when waiting
is not worth it. It can be set when the Operation is created, so the rotation runs to its end in
one go, or later:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-ca-leak, namespace: fleet-site}
spec:
  clusterRef: {name: site}
  rotate: {target: ca, finishNow: true}
```

```text
$ kubectl patch cop site-ca-2026 -n fleet-site --type merge -p '{"spec":{"rotate":{"finishNow":true}}}'
operation.fleet.chalkos.dev/site-ca-2026 patched
$ kubectl patch cop site-ca-2026 -n fleet-site --type merge -p '{"spec":{"rotate":{"finishNow":false}}}'
The Operation "site-ca-2026" is invalid: spec.rotate: Invalid value: "object": finishNow cannot be unset once set
```

Once set, `finishNow` stays set, because the rotation may already have finished past a guard. A
guard that protects data is not overridable and still holds, such as the Kubernetes flavor's
`encryptedCurrent`, which keeps the old encryption key while etcd still holds objects encrypted
with it. What `finishNow` passes stops working at the finish: the old cluster CA's client
certificates, or the kubeconfigs not refreshed yet.

### Failures and resumes

What fails before the rotation begins ends the Operation `Failed`: a target the cluster's images
do not declare, or a rotation the store refuses to start. A node that does not answer, a store the
controller cannot read, or a lost Lease is tried again. Once the store records the rotation, it
cannot be abandoned: every failure sets `Paused` with reason `RetryWait`, and the controller steps
the rotation again after `--run-retry`.

The rotation's state lives in the cluster's secrets store, as with chalkctl, and the Cluster's
`status.trust.rotation` shows it. `status.rotation` on the Operation mirrors it. The rotation the
store records belongs to the oldest unfinished Operation that rotates its target:

- After a controller restart, that Operation goes on with the recorded rotation.
- A rotation that `chalkctl rotate` began is taken over by the first Operation of its target.
- A younger Operation of the same target waits for the older one, with reason `RotationRuns`, and
  starts a new rotation once that one ended.
- An Operation of another target waits while the store records a rotation, with reason
  `RotationRuns`. A cluster runs one rotation at a time.
- An Operation whose rotation the store no longer records, as after `chalkctl rotate --resume`
  finished it, ends `Succeeded` with reason `Ended`.

## Outputs that go stale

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
$ kubectl get cop alice-kubeconfig -n fleet-site -o yaml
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

| Status | Reason | Meaning |
|---|---|---|
| `False` | `Current` | The outputs were made from the materials as the store holds them. |
| `True` | `MaterialsChanged` | A material changed; the refresh waits for the cluster's Lease. |
| `True` | `Refreshing` | The controller runs the operation again under the cluster's Lease. |
| `True` | `RefreshFailed` | The refresh failed; the controller tries again after `--run-retry`. |
| `True` | `NotRefreshable` | The cluster's images no longer declare the operation, its outputs as the spec maps them, or its `derivesFrom`. The controller does not try again. |

The Operation stays `Succeeded` throughout. A refresh wants the cluster's Lease like any
Operation, so it queues ahead of the cluster's runs. While the cluster is paused, the refresh
waits, and the `Stale` condition's message says `the refresh waits: the cluster site is paused`.
It runs once the cluster is unpaused. A failed refresh is tried again,
because an operation with `derivesFrom` only reads. A refresh that succeeds writes the new versions,
the new expiry and `status.refreshed`.

A rotation's finish waits for the outputs its earlier phases made stale, at its Outputs guard. The
guard names each Operation:

```text
$ kubectl get cop -n fleet-site
NAME               CLUSTER   OPERATION                    PHASE       STALE   AGE
alice-kubeconfig   site      run k8s/kubeconfig on site   Succeeded   True    2d
site-cas-2026-12   site      rotate site/cas              Paused              2m
$ kubectl get cop site-cas-2026-12 -n fleet-site -o jsonpath='{.status.rotation.guards}' | jq .
[
  {
    "kind": "Outputs",
    "name": "outputs",
    "overridable": true,
    "outputs": ["Operation fleet-site/alice-kubeconfig"],
    "reason": "1 output derived from ca was issued by the old value, which the finish stops trusting"
  }
]
$ kubectl get cop -n fleet-site
NAME               CLUSTER   OPERATION                    PHASE       STALE   AGE
alice-kubeconfig   site      run k8s/kubeconfig on site   Succeeded   False   2d
site-cas-2026-12   site      rotate site/cas              Succeeded           4m
```

Once every Operation the guard lists is current or deleted, the rotation steps again at once. The
finish itself drops the old value from the materials' trust, so the outputs go stale once more;
the controller refreshes them after the finish, and the rotation does not wait for that. An output
whose certificate has expired does not hold the finish.

An Operation that is `NotRefreshable` holds the Outputs guard until it is deleted or `finishNow`
passes the guard; the guard's line says so. Deleting a `run` Operation stops tracking its outputs,
and deletes the Secrets it owns. A copy of an output taken out of the cluster, such as a kubeconfig
copied to a laptop, is not tracked: take a new copy after the refresh.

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
metadata: {name: node2-disk-replaced, namespace: fleet-site}
spec:
  clusterRef: {name: site}
  revoke: {name: node2, reason: "disk replaced; reinstalling"}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-retire-node7, namespace: fleet-site}
spec:
  clusterRef: {name: site}
  revoke: {name: node7, retire: true}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-prune-2026-12, namespace: fleet-site}
spec:
  clusterRef: {name: site}
  pruneRevoked: {}
```

Each one takes the cluster's token, runs the cluster's pending revocations, writes the lists into
the store, has the cluster's flavor take the revocation, and pushes the new trust to every node
that answers. The Cluster's `status.trust` shows the result:

```text
$ kubectl get cluster site -n fleet-site -o jsonpath='{.status.trust}' | jq '{generation, revoked, retired}'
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
revoke phase fails, the store keeps the revocation pending, `status.revocation.pending` is `true`,
and the Cluster's `status.trust.pending` lists it. The lists are written and pushed all the same.
Every later run and Operation of the cluster runs the pending revocations first, and the
[maintenance job](runs.md#maintenance-jobs) `revocations` runs them when nothing else runs.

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
$ kubectl delete cmach node4 -n fleet-site --wait=false
machine.fleet.chalkos.dev "node4" deleted
$ kubectl get cmach node4 -n fleet-site
NAME    CLUSTER   POOL      ADDRESS        PHASE      UP-TO-DATE   AGE
node4   site      servers   192.168.1.14   Removing   True         41d
$ kubectl get cop node4-remove -n fleet-site
NAME           CLUSTER   OPERATION                PHASE       STALE   AGE
node4-remove   site      remove node4 from site   Succeeded           38s
$ kubectl get cmach node4 -n fleet-site
Error from server (NotFound): machines.fleet.chalkos.dev "node4" not found
```

The controller puts the finalizer `fleet.chalkos.dev/remove` on every Machine whose node is
installed. When such a Machine is deleted, the finalizer holds it, its phase turns `Removing`, and
the controller creates the Operation `<machine>-remove`:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata:
  name: node4-remove
  namespace: fleet-site
  labels:
    fleet.chalkos.dev/machine: node4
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
Machine whose node was never installed holds no certificate and goes at once.

The Machine's `Ready` condition says why it waits:

| Reason | Meaning |
|---|---|
| `StillListed` | The Machine was deleted, but its pool still lists it inline. Remove the entry from the pool. |
| `Removing` | `<machine>-remove` removes the node. |
| `RemoveFailed` | `<machine>-remove` failed. Delete it, and the controller creates it again. |

A remove phase that fails retires nothing, and the controller tries it again after `--run-retry`.
The Operation fails, with reason `RemoveFailed` on the Machine, when it is refused. To give up on a
remove phase that keeps failing, delete `<machine>-remove`, create a `revoke` Operation with
`retire: true` for the name, and remove the finalizer from the Machine by hand.

A Machine whose Cluster is gone goes at once, with a `NameNotRetired` warning event: no store is
left to retire its name in. A new Cluster of the same name has a new CA, which the old
certificates do not reach.

## Node certificates

A node's certificate is due for renewal two thirds into its lifetime. The controller reads that
time into the Machine's `status.os.certificateRenewAt`, next to `certificateNotAfter`, and renews
due certificates by itself:

- A delivery or an upgrade renews the certificate of each node it changes that is due.
- When nothing else runs, the [maintenance job](runs.md#maintenance-jobs) `renew` renews the due
  certificates of the unlocked nodes the controller reaches.

A `renew` Operation renews certificates now: of the nodes it names, or of every node, as after a
rotation of the node issuer.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-renew-all, namespace: fleet-site}
spec:
  clusterRef: {name: site}
  renew: {all: true}
```

```text
$ kubectl get cop site-renew-all -n fleet-site -o jsonpath='{.status.renewed} {.status.last}{"\n"}'
["node1","node2","node3","node4"] node4 serves a new node certificate; it expires 2027-12-09T11:02:40Z
```

`status.renewed` lists the nodes renewed so far. A node that fails is tried again after
`--run-retry`, and the nodes already renewed are left out. The Operation fails for a node that is
not part of the cluster, for a cluster whose documents list a retired name, and for a cluster
whose nodes renew their certificates themselves, as the Kubernetes flavor's do. The maintenance job
leaves such clusters alone too.

The controller reaches a node with a check of its certificate's dates, so a node whose certificate
has expired needs `chalkctl node renew`, run as
[Handing a cluster between chalkctl and the controller](runs.md#handing-a-cluster-between-chalkctl-and-the-controller)
describes.

## Flavor operations

`spec.run` runs an operation that the descriptor of the cluster's images declares, as
`chalkctl run` does. `operation` is `<flavor>/<operation>`, `args` holds its arguments by name,
those left out taking their defaults, and `outputs` says where each output goes:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: alice-kubeconfig, namespace: fleet-site}
spec:
  clusterRef: {name: site}
  run:
    operation: k8s/kubeconfig
    args: {user: alice, validity: 8h}
    outputs:
      kubeconfig: {secret: {name: alice-kubeconfig}}
```

```text
$ kubectl get secret alice-kubeconfig -n fleet-site -o jsonpath='{.data.kubeconfig}' | base64 -d > alice.kubeconfig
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
exception, described in [Outputs that go stale](#outputs-that-go-stale).

## Who may run what

RBAC grants `create` on `operations`, which lets a user create Operations of every kind. The
ValidatingAdmissionPolicy in `config/policy/` narrows that per kind. It asks the API server's
authorizer whether the user may `create` the virtual subresource of the Operation's kind:

| Kind | Subresource |
|---|---|
| `rotate`, `revoke`, `retire`, `unrevoke`, `prune-revoked`, `remove`, `renew` | `operations/core.<kind>` |
| a flavor operation `<flavor>/<operation>` | `operations/<flavor>.<operation>`, as `operations/k8s.kubeconfig` |

A release's `install.yaml` installs the policy with the CRDs and the controller;
[Install the controller](install.md) describes it.

The API server has no such subresources. A Role names them for the policy to check:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: rotator, namespace: fleet-site}
rules:
  - apiGroups: [fleet.chalkos.dev]
    resources: [operations]
    verbs: [create, get, list, watch, patch]
  - apiGroups: [fleet.chalkos.dev]
    resources: [operations/core.rotate, operations/core.renew]
    verbs: [create]
```

The policy checks every create, and every update that changes the spec, so setting `finishNow`
needs `operations/core.rotate` as well. A user without the subresource is refused:

```text
$ kubectl --as carol create -f site-retire-node7.yaml
Error from server (Forbidden): error when creating "site-retire-node7.yaml": operations.fleet.chalkos.dev "site-retire-node7" is forbidden: ValidatingAdmissionPolicy 'operations.fleet.chalkos.dev' with binding 'operations.fleet.chalkos.dev' denied request: user carol may not create operations/core.retire in namespace fleet-site
```

The controller's ClusterRole in `config/rbac/` grants `operations/core.remove`, for the removals it
creates. Without the policy, nothing checks the kind.

## How Operations and runs share a cluster

An Operation runs under its cluster's Lease, `chalkos-cluster-<cluster>`, the Lease the cluster's
runs take, and holds the Lease only while it acts. Operations go before runs:

- While an Operation of the cluster waits for the Lease or holds it, the Cluster's run stops at
  its next safe point, and no run starts. The Cluster's `Progressing` condition has reason
  `OperationQueued`:

  ```text
  $ kubectl get cluster site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Progressing")]}' | jq .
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

While a cluster is paused, the controller starts nothing on it: no run, no maintenance job and no
Operation. An Operation stays `Pending`, or `Paused` at a rotation's guards or while it waits to
retry, with the reason `ClusterPaused`:

```text
$ kubectl get cop site-ca-2026 -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
the cluster site is paused, so the controller starts nothing of the Operation; unpause it to go on
```

A pause does not stop the job that holds the Lease when the pause begins: that attempt goes on
until it ends. Nothing after it starts while the pause lasts. A rotation whose finish reaches its
guards after the pause began stays `Paused` until the unpause, and an attempt that failed waits
for the unpause before it is tried again. Deleting a Machine of a paused Cluster waits too: its `<machine>-remove` Operation starts once the Cluster is unpaused.
Once it is unpaused, the Operations that waited go before the cluster's runs, oldest first.

An Operation whose `clusterRef` names no Cluster of the namespace waits `Pending` with reason
`ClusterUnknown`, and one whose cluster's store cannot be read with reason `NoSecrets`.

## History

Operations stay after they end, so their status records what was done. The controller deletes
none an operator created; delete them once their record is no longer needed. Deleting a `run`
Operation deletes its output Secrets.

The controller deletes the Operations it created itself, labelled
`fleet.chalkos.dev/created-by: chalkos-controller`, `--operation-history` (7 days) after they
finished. Today these are the `<machine>-remove` Operations. They are owned by their Cluster, so
deleting the Cluster deletes them too.

## Reasons

The reasons of an Operation's `Progressing` condition:

| Reason | Phase | Meaning |
|---|---|---|
| `Queued` | `Pending` | It waits for the cluster's Lease, or for an older Operation of the cluster that the message names. |
| `LeaseHeld` | `Pending` | Another executor holds the cluster's Lease; the message names it. |
| `RotationRuns` | `Pending` | An older Operation rotates the same target, or the store records a rotation of another target. |
| `ClusterUnknown` | `Pending` | The namespace holds no Cluster of its `clusterRef`. |
| `ClusterPaused` | `Pending` or `Paused` | Its Cluster is paused; it starts once the Cluster is unpaused. |
| `NoSecrets` | `Pending` | The cluster's secrets store cannot be read; the controller reads it again after `--retry-interval`. |
| `Running` | `Running` | It holds the cluster's Lease and acts. |
| `Guard` | `Paused` | A rotation's finish waits at the guards the message names. |
| `GuardOverdue` | `Paused` | As `Guard`, and a guard has held longer than its flavor expects. |
| `RetryWait` | `Paused` | An attempt failed; the controller tries again after `--run-retry`. |
| `Succeeded` | `Succeeded` | It is done; the message says what it did. |
| `Ended` | `Succeeded` | The store no longer records its rotation, which ended outside the Operation. |
| `Failed` | `Failed` | It was refused; the message says why. |

The reasons of the `Stale` condition are in [Outputs that go stale](#outputs-that-go-stale).

## Flags

| Flag | Default | Meaning |
|---|---|---|
| `--operation-timeout` | `10m` | How long a rotation waits for one node to confirm a phase, as `chalkctl rotate --timeout`. |
| `--operation-history` | `168h` | How long the controller keeps the Operations it created itself once they finished. |
| `--run-retry` | `5m` | How long a failed attempt, or a failed refresh, waits before the controller tries again. |
| `--run-lease-duration` | `1m` | How long the cluster's Lease holds after each renewal; an Operation whose Lease another executor holds tries again every half of it. |
