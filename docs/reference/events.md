---
title: "Events"
description: "Every Kubernetes event the chalkos controller records, per kind"
---

# Events

The controller records Kubernetes Events on the objects it acts on. `kubectl events` lists those
of one object:

```text
$ kubectl events -n chalkos --for cluster.fleet.chalkos.dev/site
LAST SEEN   TYPE      REASON          OBJECT         MESSAGE
3h          Normal    RunStarted      Cluster/site   upgrade of 3 nodes
3h          Normal    RunSucceeded    Cluster/site   run site-20261208-41 succeeded
12m         Normal    RunStarted      Cluster/site   deliver of 2 nodes
5m          Normal    RunStopped      Cluster/site   run site-20261208-42 stopped at a safe point (requested)
2m          Normal    RunResumed      Cluster/site   resuming run site-20261208-42 (deliver) of 2 nodes, 1 done
10s         Normal    RunSucceeded    Cluster/site   run site-20261208-42 succeeded
```

No event message holds the value of a secret: the controller replaces each with `<redacted>`.
[Replacing and disrupting machines](../concepts/disruptions.md) shows the replace and disruption
events in the order a replacement and a disruption record them.

## Cluster

| Reason | Type | Meaning |
|---|---|---|
| `SecretsCreated` | Normal | The controller created the cluster's secrets store with a new cluster CA. |
| `SecretsSynced` | Normal | The controller wrote the store; the message names the materials it generated or marked orphaned. |
| `TagMoved` | Warning | A tag of `spec.images` names another digest than the one pinned. See [Pinned images](../concepts/pinned-images.md). |
| `ImagesResolved` | Normal | The controller pinned the images again after `fleet.chalkos.dev/resolve-images`. |
| `RunStarted` | Normal | A delivery, upgrade, bring-up or [maintenance job](../concepts/maintenance-jobs.md) started. |
| `RunResumed` | Normal | The controller resumed its unfinished run. |
| `RunSucceeded` | Normal | The run took every node where it should, the bring-up is done, or the maintenance job ended. |
| `RunStopped` | Normal | The run stopped at a safe point, as it was asked to. |
| `RunFenced` | Warning | A node accepted a newer token from another executor; the message names it. |
| `RunRolledBack` | Warning | The delivery's trial was rolled back. |
| `RunFailed` | Warning | The run or maintenance job failed; the message names the node and the error. |
| `RunNotStarted` | Warning | The controller could not prepare the run, as when the cluster's objects do not build it or the secrets store cannot be read. |

## Machine

| Reason | Type | Meaning |
|---|---|---|
| `FingerprintPinned` | Normal | The controller trusted the certificate of a node in maintenance mode on first use; the message gives its fingerprint. |
| `FingerprintVerified` | Normal | The node's certificate has the fingerprint `spec.fingerprint` names. |
| `FingerprintChanged` | Warning | The node in maintenance mode presents another certificate than on the last attempt; the message names both. |
| `BootstrapClientAccepted` | Normal | The node accepted a [bootstrap client](../concepts/bootstrap-clients.md); the message names its Secret. |
| `InstallSent` | Normal | The node accepted the install and reboots into the installed image. |
| `InstallWarning` | Warning | A warning of the install's preflight. |
| `InstallFailed` | Warning | An install did not happen, with a reason that is new. The message gives the reason of the `Installed` condition. |
| `Installed` | Normal | The node runs its installed image. |
| `UnknownIdentity` | Warning | The server at an installed node's address presents a certificate the cluster CA did not issue, and gets no install. |
| `Removing` | Normal | The controller removes the node through its `<machine>-remove` Operation. |
| `NameNotRetired` | Warning | The Machine's Cluster is gone, so the Machine goes without its name being retired. |
| `ReplaceRequested` | Normal | A replace request appeared on a Machine of a Provision; the message names its source and reason. |
| `AddressChanged` | Warning | The class renders another address for an installed node; the Machine keeps its address and is replaced. |
| `ReplaceIgnored` | Warning | A replace request on a Machine no Provision made, which the controller does not replace. |
| `DisruptionRequested` | Normal | A disrupt request appeared, and the controller created `<machine>-disrupt`; the message gives the request's reason. |
| `DisruptionApproved` | Normal | The node is held; the infrastructure may interrupt it. |
| `DisruptionHeldBack` | Warning | The hold failed, such as a quorum gate that denied it. The message gives the error and when the controller tries again. |
| `DisruptionOverdue` | Warning | The disruption has been approved longer than `--disruption-overdue`; the controller keeps the node held and waits for the request to clear. |
| `DisruptionReturned` | Normal | The request cleared after approval; the controller checks the node. |
| `DisruptionDone` | Normal | The node passed its ready gates and was released. |
| `DisruptionCancelled` | Normal | The request cleared before approval. |

## Operation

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
| `RefreshFailed` | Warning | Running it again failed. The message says whether the controller tries again. |

## Provision

| Reason | Type | Meaning |
|---|---|---|
| `MachineGone` | Normal | A Machine of the Provision was deleted; the Provision replaces its member. |
| `Surge` | Normal | A member surges to replace another; the message names both and the reason. |
| `Replaced` | Normal | A replacement joined, and the member it replaces is removed. |
