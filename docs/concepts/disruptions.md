---
title: "Replacing and disrupting machines"
description: "How the chalkos controller replaces a provisioned machine or holds a node while its infrastructure interrupts it, from requests that users, classes and the controller set on Machines"
---

# Replacing and disrupting machines

Infrastructure sometimes has to take a node away, as when a VM's host drains or a server needs a
firmware update. A Machine carries a request for each case, and the
controller runs a procedure that keeps the cluster safe while it happens:

- A replace request removes the machine for good. The machine's Provision adds a new member, waits
  until it has joined the cluster, and then removes the old member.
- A disrupt request keeps the machine, which its infrastructure interrupts in place. The controller
  holds the node with the flavor's reboot steps, such as a quorum check and a drain, and approves
  the interruption. Once the request clears, it waits for the node to come back and releases it.

The examples on this page come from the controller's end-to-end test, which runs the
[KubeVirt example](../guides/kubevirt.md) on a kind cluster named `chalkos-e2e`: the cluster `prod`
in the namespace `prod`, with the control plane `prod-control-plane-bjtvb` and the worker
`prod-workers-64jb9`.

[Provisioning machines](course/provisioning-machines.md), a chapter of the course, steps through a
host drain that replaces a member and through a hold for maintenance.

## Where requests come from

Each request is an annotation on the Machine, and the annotation's value is the reason. An empty
value, or no annotation, is no request. Three sources set them:

| Request | User annotation | Class annotation | Controller |
|---|---|---|---|
| replace | `fleet.chalkos.dev/replace` | `fleet.chalkos.dev/replace-requested` | the class renders a new address for an installed node |
| disrupt | `fleet.chalkos.dev/disrupt` | `fleet.chalkos.dev/disrupt-requested` | none |

Users and classes write separate keys because they write differently. A class's graph renders its
annotation through server-side apply, and it removes the annotation by leaving it out, which takes
away only the fields that the class's field manager owns. A user writes with `kubectl annotate`. With
separate keys, a class that stops rendering its request leaves a user's request alone, and a user's
removal does not race the class's next apply.

`fleet.chalkos.dev/replace=true` is a request too: the value `true` reads as "requested with
fleet.chalkos.dev/replace".

A user sets a request with `kubectl annotate`, and removes it with the key followed by `-`:

```console
$ kubectl annotate cmach prod-workers-94255 -n prod fleet.chalkos.dev/disrupt=e2e
machine.fleet.chalkos.dev/prod-workers-94255 annotated
$ kubectl annotate cmach prod-workers-94255 -n prod fleet.chalkos.dev/disrupt-
machine.fleet.chalkos.dev/prod-workers-94255 annotated
```

A class renders its annotation from its infrastructure's state, such as a VM whose host drains.
The [class contract](../reference/class-contract.md) lists what a class must do for that.

## How a replacement runs

A replace request works on Machines that a Provision made. The Provision's `status.members` lists
each member, with the member it replaces and the reason it is replaced:

```yaml
status:
  members:
    - name: prod-workers-64jb9
      state: Running
      replaceReason: evacuating from chalkos-e2e-worker3
    - name: prod-workers-94255
      state: Joining
      replaces: prod-workers-64jb9
```

On each pass, the Provision takes every member whose Machine carries a request, oldest first:

1. A member without a replacement gets one: a new member, the surge, with `replaces` naming it.
   The controller copies the request's reason into the old member's `replaceReason`. A Provision
   runs one surge at a time, so another requested member waits.
2. While the surge exists and has not joined, nothing changes.
3. Once the surge's Machine runs and carries the condition `Joined=True`, the old member turns
   `Removing`. Its Machine's finalizer runs the cluster's remove phase through the Operation
   `<machine>-remove`, which drains the node, has it leave etcd if it is a control plane, and
   retires its name. Then the old member's other objects go, such as its VM and disks.

`Joined` comes from the flavor's own `join.joined`, which a bring-up checks for each node it joins.
For chalkos-k8s, that means the Kubernetes Node is Ready and, for a control plane, the node is an
etcd voter with current control-plane pods. The Machine's `Running` phase comes earlier, as soon as
chalkd answers in normal mode, so a Provision that removed the old member at `Running` would take
away a control plane before its replacement votes.

### A replacement in the end-to-end test

The test drains the host `chalkos-e2e-worker3`, which runs the worker's VM. KubeVirt records the
drain in the VM instance's `status.evacuationNodeName`, and `kubevirt-node` renders it as the
Machine's replace request. The listings below were sampled every few seconds while the drain ran.

Before the drain, the pool has one member:

```console
$ kubectl get provision prod-workers -n prod \
    -o jsonpath='{range .status.members[*]}{.name} {.state} {.replaces} {.replaceReason}{"\n"}{end}'
prod-workers-64jb9 Running
```

At the next sample, seconds after the drain started, the request is on the Machine, the surge exists, and the old
member holds the reason:

```console
$ kubectl get vmi -n prod -o custom-columns=NAME:.metadata.name,NODE:.status.nodeName,EVACUATING:.status.evacuationNodeName,PHASE:.status.phase
NAME                       NODE                  EVACUATING            PHASE
prod-control-plane-bjtvb   chalkos-e2e-worker    <none>                Running
prod-workers-64jb9         chalkos-e2e-worker3   chalkos-e2e-worker3   Running
prod-workers-94255         <none>                <none>                Pending
$ kubectl get cmach prod-workers-64jb9 -n prod -o jsonpath='{.metadata.annotations}'
{"fleet.chalkos.dev/replace-requested":"evacuating from chalkos-e2e-worker3"}
$ kubectl get cmach prod-workers-64jb9 -n prod \
    -o jsonpath='{.status.conditions[?(@.type=="Replacement")].reason}: {.status.conditions[?(@.type=="Replacement")].message}'
Surging: prod-workers-94255 joins: evacuating from chalkos-e2e-worker3
$ kubectl get provision prod-workers -n prod \
    -o jsonpath='{range .status.members[*]}{.name} {.state} {.replaces} {.replaceReason}{"\n"}{end}'
prod-workers-64jb9 Running  evacuating from chalkos-e2e-worker3
prod-workers-94255 Pending prod-workers-64jb9
```

The surge's VM starts on the pool's other host, `chalkos-e2e-worker2`, 45 seconds later, and its
member turns `Joining`. About a minute and a quarter after that it runs. The cluster's bring-up
then joins it, and 45 seconds later the old member turns `Removing`:

```console
$ kubectl get provision prod-workers -n prod \
    -o jsonpath='{range .status.members[*]}{.name} {.state} {.replaces} {.replaceReason}{"\n"}{end}'
prod-workers-64jb9 Removing  evacuating from chalkos-e2e-worker3
prod-workers-94255 Running prod-workers-64jb9
```

The remove phase drains the old node in the workload cluster and retires its name, and the
Provision deletes the old VM. With the VM gone, KubeVirt lets the drain finish. The whole
replacement took under three minutes. The Machine and the Provision record each step as an event:

```console
$ kubectl get events -n prod --sort-by .lastTimestamp \
    --field-selector involvedObject.name=prod-workers-64jb9,involvedObject.kind=Machine
LAST SEEN   TYPE     REASON             OBJECT                       MESSAGE
9m48s       Normal   ReplaceRequested   machine/prod-workers-64jb9   requested by the class with fleet.chalkos.dev/replace-requested: evacuating from chalkos-e2e-worker3
7m2s        Normal   Removing           machine/prod-workers-64jb9   removing the node through Operation prod-workers-64jb9-remove
$ kubectl get events -n prod --sort-by .lastTimestamp \
    --field-selector involvedObject.name=prod-workers,involvedObject.kind=Provision
LAST SEEN   TYPE     REASON     OBJECT                   MESSAGE
9m48s       Normal   Surge      provision/prod-workers   prod-workers-94255 replaces prod-workers-64jb9: evacuating from chalkos-e2e-worker3
7m2s        Normal   Replaced   provision/prod-workers   prod-workers-94255 joined; prod-workers-64jb9 is removed
```

While the surge joins, the Provision's `Ready` condition is `False` with reason `Replacing`, and
its message names the member, the reason and the surge's state, such as
`replacing prod-workers-64jb9 (evacuating from chalkos-e2e-worker3): prod-workers-94255 joins`.

### When a request goes away

A replacement whose surge exists completes. Once the surge exists, the old member's
`replaceReason` keeps it flagged, whether the Machine still carries the request or not. Some
infrastructure drops its signal on its own: KubeVirt clears `evacuationNodeName` when the VM
restarts, because the new VM instance starts without it. A request that clears before its surge
exists cancels the replacement, and the Machine's `Replacement` condition goes.

### Scaling during a replacement

Scaling down removes members that carry a request first, oldest request first. Once a requested
member is removed, its surge counts as an ordinary member. Surges are not counted against
`replicas` while they join, so a pool of three runs four machines during a replacement.

### Address changes

A class renders a Machine's `spec.address` from its infrastructure, such as a VM's Pod IP, which a
restarted VM changes. Once a node was installed, a new address replaces the machine: the Machine
keeps the address its node was installed and joined under, and the controller records the reason
`address changed from <old> to <new>` on the member and the warning `AddressChanged` on the
Machine. The next pass surges as for any request. The old Machine then reads `Unreachable`, or
`OtherNode` or `UnknownIdentity` if another VM took the old address; all three are safe, because
the controller sends nothing to a server it does not trust. The remove phase drains the old node
through another node of the cluster, so the remove phase does not need the dead node.

Before the first install, the new address is applied in place, since a node in maintenance mode
holds nothing yet. No setting turns address replacement off.

## How a disruption runs

A disrupt request works on every installed Machine, whether a Provision made it or a pool lists it.
The controller creates the Operation `<machine>-disrupt`, which runs under the cluster's Lease
like every other Operation. The handshake between the class, the Machine and the Operation:

```mermaid
sequenceDiagram
    participant Class as class graph or user
    participant M as Machine
    participant MR as Machine reconciler
    participant Op as Operation <m>-disrupt
    participant Node as node and flavor hooks
    Class->>M: annotation disrupt-requested="firmware: bmc 2.14"
    MR->>M: Disruption=True/Pending
    MR->>Op: create spec.disrupt {name: m}
    Op->>Op: wait for the cluster's Lease
    Op->>Node: beforeReboot gates and actions (quorum, reserve, move leader, drain)
    Op->>M: Disruption=True/Approved
    Class->>Class: forEach over approved Machines renders the action
    Note over Class,Node: the infrastructure interrupts the node
    Class->>M: annotation cleared
    Op->>M: Disruption=True/Returning
    Op->>Node: wait until healthy (any boot of its image), ready gates
    Op->>Node: afterReboot actions (uncordon, release reservation)
    Op->>M: Disruption=False/Done
```

The steps are those of a reboot, with the reboot left to the infrastructure. The Operation holds
the node with the flavor's `beforeReboot` gates and actions. For chalkos-k8s these are the etcd
quorum gate, the etcd restart reservation, the move of etcd's leader, the drain and the release of
the API's VIP. It then sets `Disruption=Approved`, which is the only state a class may act on.
The interruption may keep the boot, as a live migration does, or reboot the node, as a firmware
update does: the Operation accepts any boot of the image the node ran. After the `ready` gates
pass, it runs the `afterReboot` actions, for chalkos-k8s the uncordon and the release of etcd's
restart reservation.

### Holding a worker for maintenance

The end-to-end test holds the worker `prod-workers-94255` by hand, as an operator does before
work on a physical machine:

```console
$ kubectl annotate cmach prod-workers-94255 -n prod fleet.chalkos.dev/disrupt=e2e
machine.fleet.chalkos.dev/prod-workers-94255 annotated
$ kubectl get cmach prod-workers-94255 -n prod \
    -o jsonpath='{.status.conditions[?(@.type=="Disruption")].reason}: {.status.conditions[?(@.type=="Disruption")].message}'
Pending: Operation prod-workers-94255-disrupt: the Lease chalkos-cluster-prod is held by controller/chalkos-controller-8b6947b86-x4ctc#1-SVS3P7OL, renewed at 2026-12-11T21:41:29Z; the controller tries again
```

A run of the cluster held the Lease at that moment. Half a minute later the Operation has it and
holds the node, and a minute after that the node is drained and the disruption approved:

```console
$ kubectl get cmach prod-workers-94255 -n prod \
    -o jsonpath='{.status.conditions[?(@.type=="Disruption")].reason}: {.status.conditions[?(@.type=="Disruption")].message}'
Pending: Operation prod-workers-94255-disrupt holds the node
$ kubectl wait cmach/prod-workers-94255 -n prod --timeout 10m \
    --for=jsonpath='{.status.conditions[?(@.type=="Disruption")].reason}'=Approved
machine.fleet.chalkos.dev/prod-workers-94255 condition met
$ kubectl get lease chalkos-cluster-prod -n prod -o jsonpath='{.spec.holderIdentity}'
controller/chalkos-controller-8b6947b86-x4ctc/prod-workers-94255-disrupt#1-XZ7TML4S
$ kubectl --kubeconfig prod.kubeconfig get node prod-workers-94255 -o jsonpath='{.spec.unschedulable}'
true
```

The node may go down now. Removing the request says that the work is done:

```console
$ kubectl annotate cmach prod-workers-94255 -n prod fleet.chalkos.dev/disrupt-
machine.fleet.chalkos.dev/prod-workers-94255 annotated
$ kubectl get cmach prod-workers-94255 -n prod \
    -o jsonpath='{.status.conditions[?(@.type=="Disruption")].reason}: {.status.conditions[?(@.type=="Disruption")].message}'
Returning: the request cleared; the controller waits for the node to be healthy and pass its ready gates
$ kubectl wait cmach/prod-workers-94255 -n prod --timeout 20m \
    --for=jsonpath='{.status.conditions[?(@.type=="Disruption")].reason}'=Done
machine.fleet.chalkos.dev/prod-workers-94255 condition met
$ kubectl get events -n prod --sort-by .lastTimestamp \
    --field-selector involvedObject.name=prod-workers-94255,involvedObject.kind=Machine | grep Disruption
6m53s       Normal    DisruptionRequested   machine/prod-workers-94255   e2e; Operation prod-workers-94255-disrupt holds the node
5m16s       Normal    DisruptionApproved    machine/prod-workers-94255   the node is held; the infrastructure may interrupt it: e2e
5m13s       Normal    DisruptionReturned    machine/prod-workers-94255   the request cleared; the controller waits for the node to be healthy and pass its ready gates
4m2s        Normal    DisruptionDone        machine/prod-workers-94255   the node came back and was released
```

From the request to `Done` took three minutes, most of them for the drain and the uncordon. The
node in the workload cluster is schedulable again.

### Holding a control plane

A hold that would cost the cluster its availability needs the cluster's consent, the same consent
a run needs. chalkos-k8s's `etcd-quorum` gate is disruptive for an etcd voter while the cluster has
fewer than three, so a request on the only control plane of a cluster is held back:

```console
$ kubectl annotate cmach prod-control-plane-x7k2q -n prod fleet.chalkos.dev/disrupt=maintenance
machine.fleet.chalkos.dev/prod-control-plane-x7k2q annotated
$ kubectl get cmach prod-control-plane-x7k2q -n prod \
    -o jsonpath='{.status.conditions[?(@.type=="Disruption")].reason}: {.status.conditions[?(@.type=="Disruption")].message}'
Pending: Operation prod-control-plane-x7k2q-disrupt: etcd loses its quorum while prod-control-plane-x7k2q reboots, and the cluster's API is down meanwhile; set spec.rollout.allowDisruption on the Cluster, and on a MachinePool of the nodes that sets a rollout, to go ahead
```

The Operation tries again every `--run-retry` until the request is removed or the cluster allows
disruption. To allow it, set `allowDisruption` on the Cluster, and on the MachinePool too if the
pool sets a `rollout` of its own:

```sh
kubectl patch cluster prod -n prod --type merge -p '{"spec":{"rollout":{"allowDisruption":true}}}'
```

The next attempt holds the node. The engine logs the gate's reason as allowed, and the Operation's
`status.last` shows the line until the next one replaces it:

```text
prod-control-plane-x7k2q: beforeReboot gate etcd-quorum: disruptive, allowed: "etcd loses its quorum while prod-control-plane-x7k2q reboots, and the cluster's API is down meanwhile"
```

The setting covers the cluster's runs as well, so they may then take down the API too. Set it
back to `false` once the work is done. A hold that was approved keeps the setting it started with
when the controller resumes it.

### When a disruption does not go as asked

| Situation | What happens |
|---|---|
| A `beforeReboot` gate denies, such as etcd's quorum gate | The hold fails, and the engine releases what ran. The Machine stays `Pending` with the error, records `DisruptionHeldBack`, and the Operation tries again after `--run-retry`. The infrastructure keeps waiting, so a KubeVirt drain blocks. |
| A disruptive gate's condition holds | The disrupt Operation allows disruption only where the cluster's rollout does, as a run would: `spec.rollout.allowDisruption` on the Cluster, and on the node's MachinePool if the pool sets a `rollout` of its own. Without that, the engine refuses the run before the hold starts. The Machine stays `Pending` with the gate's reason and the field to set, records `DisruptionHeldBack`, and the Operation tries again every `--run-retry`. With it, the hold goes ahead and the engine logs the gate's reason. chalkos-k8s's `etcd-quorum` gate is disruptive for an etcd voter while the cluster has fewer than three, so a control plane of a cluster with one or two control planes is held only when the cluster allows disruption. [Holding a control plane](#holding-a-control-plane) shows both cases. |
| The hold runs longer than `--operation-timeout` | The same as a gate that denies. |
| The request is removed while the Operation waits for the Lease | The controller deletes the Operation, and the Machine turns `Cancelled`. |
| The request is removed while the hold runs | The Operation releases the node without the wait for a boot, and the Machine turns `Cancelled`. |
| The request never clears after approval | The node stays held and the Lease stays taken. After `--disruption-overdue` (1 hour) the Machine records the warning `DisruptionOverdue`. The controller waits on, since it cannot undo an interruption. Removing the request ends it. |
| The node does not come back after the request cleared | The attempt waits up to `--operation-timeout` and fails with the node still held. The Operation turns `Paused` with reason `RetryWait` and the error in its `status.retry`, while the Machine keeps its `Returning` message. Every `--run-retry` the Operation resumes the run and waits for the node again, so a node that is repaired meanwhile passes its `ready` gates and is released. As with a reboot that never boots, repair the node or replace it with `fleet.chalkos.dev/replace`. |
| The node is unreachable before the hold | The hold fails and is tried again, and the Machine stays `Pending`. Replacing the machine is the way out. |
| A `disrupt` Operation made by hand for a Machine without a request | It fails: the request is what the infrastructure clears, so the Operation would approve nothing. |

A removed request after approval always means "the infrastructure is done", whoever removed it.

A Machine whose node was never installed is approved at once, with no Operation, since nothing runs
there to hold. A new request after a finished disruption deletes the old Operation, and the
controller creates a new one.

## How requests fit with pause, runs and the Lease

| With | Replace | Disrupt |
|---|---|---|
| Provision `paused: true` | Nothing surges and nothing is removed. Requests stay on the Machines, and `Replacement` keeps its last reason. The unpause continues. | Unaffected: the Machine reconciler handles disruptions, not the Provision. |
| Cluster `paused: true` | The surge's VM boots, but the controller does not install a paused cluster's node, so the surge never joins and the old member stays. The unpause continues. | The Operation waits with reason `ClusterPaused`, and the Machine stays `Pending`. |
| Cluster released | The controller reads no node, so nothing joins and the old member stays. | No Operation. The Machine stays `Pending` with "the controller released the cluster: remove the request, or take the cluster back". |
| The cluster's runs | The surge joins through the cluster's bring-up, and the old member leaves through `<machine>-remove`. Both take the cluster's Lease in turn. | The Operation queues for the Lease like any Operation, and a running run stops at its next safe point. While a disruption is approved, it holds the Lease, so no run reboots another node meanwhile. |
| Each other | A member being replaced gets no disruption: its Machine stays `Disruption=True/Pending` with "the member is being replaced". | A disruption that is already `Approved` goes on until its request clears. |
| One at a time | One surge per Provision. | One Operation holds the cluster's Lease, so one node of a cluster is disrupted at a time. |

A surge that cannot be placed, such as a VM that KubeVirt keeps `Pending` for lack of a host,
stays `Pending` or `Joining`. The old member keeps running, and a host drain keeps waiting. The
Provision's `Ready` message says which state the surge is in.

## While the controller is down

Requests wait. Nothing renders a class's request, nothing surges and no Operation runs. KubeVirt
keeps refusing the eviction of a VM whose eviction strategy is `External`, so a host drain blocks
until the controller is back and the replacement has joined. An approved disruption stays
approved, and its Operation resumes from its record: a node held before the restart is not held
again, and a node handed over waits for the same request to clear.

The controller writes an approval to the Machine before the Operation records it, and the
Machine's `Done` before the Operation's success, while the Operation still holds the cluster's
Lease. A controller that stops between the two writes leaves them apart, and the next one joins
them up again. An Operation's end leaves the Machine alone while another disrupt Operation of
the Machine's cluster started and has not ended. A resumed Operation that finds its node
held and the Machine `Approved` or `Returning` takes the approval as given, even when the request
cleared meanwhile, and waits for the node to come back. The Machine reconciler ends a Machine still
`True` from its succeeded Operation, with the Operation's reason and message.

## Static Machines

A Machine that no Provision made, such as one a MachinePool lists inline or one that chalkctl's
cluster import wrote, has no member to surge:

- A replace request changes nothing. The Machine gets `Replacement=False/NotProvisioned` and one
  `ReplaceIgnored` warning.
- A disrupt request works as on any Machine. It gives physical machines a maintenance handshake:
  set the request, wait for `Approved`, do the work, remove the request.
- A new address is an explicit change of the Machine, or of its entry in the pool, and replaces
  nothing.

## Reference

- [Class contract](../reference/class-contract.md): what a class renders and reads for requests.
- [Conditions](../reference/conditions.md#machine): `Replacement`, `Disruption` and `Joined` on
  Machines, and the Provision's `Ready` reason `Replacing`.
- [Events](../reference/events.md#machine): the request, surge and disruption events.
- [Operations](operations.md#disrupting-a-node): the `disrupt` Operation, its status and its
  history.
- [Flags](../reference/flags.md): `--disruption-overdue`, `--run-retry` and `--operation-timeout`.
- [KubeVirt guide](../guides/kubevirt.md#evacuate-a-host): a host drain and a maintenance hold on
  the example cluster.
