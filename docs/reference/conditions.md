---
title: "Conditions"
description: "Every condition the chalkos controller writes, per kind, with its reasons"
---

# Conditions

The controller reports the state of each object in `status.conditions`. This page lists every
condition per kind with its reasons. The concept pages explain what the controller does in each
case. To read one condition's message:

```sh
kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
```

## Cluster

### Ready {#cluster-ready}

Whether the cluster's objects build it, as [Clusters](../concepts/clusters.md) describes.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Built` | The cluster builds, and so does each node's config. |
| `False` | `BuildFailed` | The cluster's objects do not build it, such as a pool whose `imageName` the Cluster's `images` do not define. The message gives the error. |
| `False` | `NodeConfigFailed` | The config of some nodes does not build. The message gives the error. |

### SecretsReady

The state of the cluster's [secrets store](../concepts/clusters.md#the-secrets-store).

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Synced` | The store holds the materials the cluster's images declare. |
| `True` | `Paused` | The cluster is paused. The controller reads the store and does not change it. |
| `False` | `ImagesUnread` | An image of the cluster cannot be read, so the store lacks what it declares. Its cluster CA and node issuer are there. The message names the image and the error. |
| `False` | `SecretNotFound` | The Secret `spec.secrets.secretRef` names does not exist. |
| `False` | `SecretsInvalid` | The Secret has no key `secrets.json`, holds a file this chalkos does not read or the file of another cluster, or a `<cluster>-secrets` exists that the controller did not create. |
| `False` | `SyncFailed` | The images declare what the store cannot take, such as two pools whose images declare different materials, a material whose type changed, or a store of another flavor than the cluster's. |
| `False` | `Paused` | The cluster is paused and has no store, so the controller creates none. |
| `Unknown` | `BuildFailed` | The cluster's objects do not build it. The controller reads an existing store and does not sync it, and creates none. |

The controller tries again every `--retry-interval` after `ImagesUnread`, `SecretNotFound` and
`SecretsInvalid`. A change to the cluster's objects fixes `SyncFailed`.

### Progressing {#cluster-progressing}

What the controller decided about the cluster's runs, as [Runs](../concepts/runs.md) describes.
It is `True` while a run changes the cluster's nodes, or is being stopped, and `False` otherwise.

| Reason | Status | Meaning |
|---|---|---|
| `OperationQueued` | `True` or `False` | An Operation of the cluster, named in the message, waits for the cluster's Lease or holds it: a run that goes on stops at its next safe point (`True`), and no run starts (`False`). |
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
| `ForeignRun` | `False` | `status.run` holds an unfinished run of another executor. |
| `NotResumable` | `False` | `status.run` holds an unfinished run of a [controller up to v0.8.0](../concepts/runs.md#runs-of-an-older-controller), which the controller does not resume. |
| `LeaseHeld` | `False` | Another executor holds the cluster's [Lease](../concepts/lease.md). |
| `ImagesNotPinned` | `False` | An image of the Cluster is not [pinned](../concepts/pinned-images.md) to a digest yet. |
| `DesiredUnknown` | `False`, or `True` with `Running` | The desired image or config of a node is not known; the controller neither starts nor stops a run. |
| `NodeConfigFailed` | `False` | The config of some nodes does not build. The Cluster's `Ready` condition gives the error. |

### Initialized

Whether the cluster needs a bring-up.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Bootstrapped` | The secrets store records the cluster's bootstrap. The message says when. |
| `True` | `NoBootstrap` | The cluster's images declare no bootstrap. |
| `False` | `NotBootstrapped` | The images declare a bootstrap, which the store does not record yet. |

### ImagesPinned

Whether each image of `spec.images` is pinned to a digest, as
[Pinned images](../concepts/pinned-images.md) describes.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Pinned` | Each image is pinned to the digest its reference names. |
| `False` | `TagMoved` | A tag names another digest now. The nodes keep the pinned one. |
| `False` | `ImagesUnread` | An image's reference cannot be read: its registry does not answer, or its index lacks the architecture of a Machine. An image that is pinned keeps its pin, and one that is not stays unpinned. The message names the image and the error. |

## MachinePool

### Ready {#machinepool-ready}

| Status | Reason | Meaning |
|---|---|---|
| `True` | `MachinesApplied` | The pool has a Machine for each of its inline machines. |
| `False` | `MachineConflict` | A Machine of a name the pool lists exists, and the pool does not own it. The message names it. |

## Machine

### AddressKnown

`True` with reason `Address` once the Machine has an address, `False` with reason `NoAddress`
before. A Machine without an address stays `Pending`.

### Ready {#machine-ready}

Whether the controller reaches the node, as [Machines](../concepts/machines.md) describes.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Reachable` | The node answers with its node certificate. |
| `False` | `Unreachable` | The node does not answer. The message gives the error. |
| `False` | `OtherNode` | The node at the address is another node of the cluster. |
| `False` | `UnknownIdentity` | The Machine ran as an installed node, and the server at its address now presents a certificate the cluster CA did not issue. The message names the certificate's issuer and fingerprint. The controller sends it no install while `spec.fingerprint` is unset. |
| `False` | `Installing`, `Rebooting` and the reasons of [Installed](#installed) | The node says it waits in maintenance mode, or presents a certificate the cluster CA did not issue, and the controller installs it. |
| `False` | `SecretsBehind` | The node holds a newer trust generation than the store, so the store is an older copy. Restore the newer one. |
| `False` | `NoCluster` | The Cluster the Machine's `clusterRef` names does not exist. |
| `False` | `NoSecrets` | The cluster's secrets store cannot be read. The message gives the error. |
| `False` | `StillListed` | The Machine was deleted, but its pool still lists it inline. Remove the entry from the pool. A pool that is being deleted lists none of its Machines. |
| `False` | `Removing` | `<machine>-remove` removes the node. |
| `False` | `RemoveFailed` | `<machine>-remove` failed. Delete it, and the controller creates it again. |
| `False` | `RemoveNameTaken` | An Operation `<machine>-remove` exists that does not remove this Machine and is not the ended removal of an earlier Machine of the name. Delete it, or wait for it to end. |

### Installed

Whether the node is installed, as [Machines](../concepts/machines.md#installing-a-node-from-maintenance-mode)
describes. An install that does not happen sets `Installed=False` with one of the reasons from
`Paused` on. A reason that stands sets the phase `Failed`, and the controller tries it again
every `--observe-interval`. A passing one is tried again after `--retry-interval`, then after as
long as the node has not been installed, up to `--observe-interval`.

| Reason | Stands | Meaning |
|---|---|---|
| `Installed` | | `True`: the node runs its installed image. |
| `Installing` | | The controller installs the node from maintenance mode. |
| `Rebooting` | | The node accepted the install and reboots into the installed image. |
| `Paused` | no | The Cluster is paused, so the controller installs nothing. The phase stays `Maintenance`. |
| `Unreachable` | no | The node does not answer. The phase turns `Unreachable`. |
| `NormalMode` | no | The node answered in normal mode, as right after it rebooted into an install. The phase stays as it was; the next read observes the node. |
| `FingerprintMismatch` | yes | The node presents another certificate than `spec.fingerprint` names. Nothing was sent. |
| `BootstrapRefused` | yes | The node's image, or the pool's, carries a Bootstrap CA that issued none of the client certificates the controller presents. The message names the CAs the node accepts. See [Bootstrap clients](../concepts/bootstrap-clients.md). A node of another cluster at the address fails this way too. |
| `BootstrapClientInvalid` | yes | A Secret that the Cluster's `spec.bootstrapClients` names does not exist, or its `tls.crt` and `tls.key` hold no certificate and key of one pair. Nothing was sent. |
| `BootstrapClientExpired` | yes | The certificate of a Secret that `spec.bootstrapClients` names has expired. Issue a new one with `chalkbuild bootstrap-ca client` and replace the Secret. Nothing was sent. |
| `NameNotIssuable` | yes | The machine's name is retired, or its cutoff lies ahead. Give the machine a new name. |
| `ConfigFailed` | yes | The node's config does not build. |
| `ImageUnreadable` | no | The pool's image cannot be read from its registry. |
| `PlatformMismatch` | yes | The node runs an image of another platform than its pool's image. |
| `SecretsMissing` | no | The pool's image declares materials the store lacks; the Cluster reconciler adds them. |
| `ConfigRefused` | yes | The pool's image refuses the node's config. The message says why. |
| `PasswordFallback` | yes | The node's storage falls back to a password, which the controller cannot ask for. Use the fallback `recovery-key` or `none`, or install the node with `chalkctl install`. |
| `StoreChanged` | no | The secrets store moved on while the install was prepared. |
| `InstallFailed` | no | The node failed the install, such as an installer that finds the system disk holding another node; the controller never wipes it. The next attempt continues the install. |
| `BuildFailed` | no | The cluster's objects do not build it. |
| `NotInCluster` | yes | The machine is no node of its cluster, as when its pool no longer lists it. |

### Disruption

The Machine's disruption handshake with its infrastructure, written by the Machine reconciler and
the Operation `<machine>-disrupt`. A Machine that never had a disrupt request has no `Disruption`
condition. [How a disruption runs](../concepts/disruptions.md#how-a-disruption-runs) describes the
handshake.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Pending` | A request stands, and the controller holds the node or waits to: for the cluster's Lease, for the `beforeReboot` steps, or to retry a hold that failed. The message says which. A Machine whose member is being replaced, or whose cluster the controller released, waits here too. |
| `True` | `Approved` | The node is held. The infrastructure may interrupt it now. A Machine whose node was never installed is approved at once, since nothing runs there to hold. |
| `True` | `Returning` | The request cleared. The controller waits for the node to be healthy and pass its `ready` gates, then releases it. |
| `False` | `Done` | The last disruption finished: the node came back and was released. `lastTransitionTime` says when. |
| `False` | `Cancelled` | The request cleared before approval. The node was released without an interruption. |

A class acts on the reason `Approved` alone: `status: True` also covers `Pending`, before the node
is held, and `Returning`, once the infrastructure is done.

### UpToDate

Whether the node runs its pool's image and its desired config.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `UpToDate` | The node runs its desired config, and its pool's image once the controller has read that image. |
| `False` | `ImageDrift` | The node runs another image than its pool's. The message names both root hashes. |
| `False` | `ConfigDrift` | The node runs another config, and its pool's image once the controller has read that image. The message names both versions. |
| `Unknown` | `NotObserved` | The controller has not read the config the node runs, or its last read failed. The message names the config it last read, if any. |
| `Unknown` | `SecretSources` | A Secret source of the config does not resolve: it names a provider other than `kubernetes://` or a Secret or key the namespace lacks, or the Secret cannot be read. `status.config.desired` stays empty. |
| `Unknown` | `NodeConfigFailed` | The node's config does not build. The Cluster turns `Ready=False` with the same reason. |
| `Unknown` | `BuildFailed` | The cluster's objects do not build it. `desired` keeps the last version the controller computed. |
| `Unknown` | `NotInCluster` | The machine is no node of its cluster, as when its pool no longer lists it. `desired` keeps the last version the controller computed. |

### Replacement

A replace request on the Machine and how its replacement stands; see
[How a replacement runs](../concepts/disruptions.md#how-a-replacement-runs). The condition is absent on
a Machine with no request, and a Machine that goes `Removing` keeps it until it is gone.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Requested` | A request stands, and the replacement has not started, because another member of the Provision is being replaced. A paused Provision keeps the reason it had. |
| `True` | `Surging` | The replacement member joins. The message names it and the reason. |
| `True` | `Removing` | The replacement joined, or the Provision scales down. The member is removed. |
| `False` | `NotProvisioned` | A replace request on a Machine no Provision made. Nothing happens. |

### Joined

`True` with reason `Joined` once a bring-up found the flavor's `join.joined` true for the node, or
the node bootstrapped the cluster; before that, the condition is absent. A Provision removes a
replaced member only once its replacement's Machine has this condition.

## Operation

### Progressing {#operation-progressing}

Why an Operation stands where it does, as [Operations](../concepts/operations.md) describes. It is
`True` while the Operation is `Pending` or `Running`, and `False` otherwise.

| Reason | Phase | Meaning |
|---|---|---|
| `Queued` | `Pending` | It waits for the cluster's Lease, or for an older Operation of the cluster that the message names. |
| `LeaseHeld` | `Pending` | Another executor holds the cluster's Lease; the message names it. |
| `RotationRuns` | `Pending` | An older Operation rotates the same target, or the store records a rotation of another target. |
| `ClusterUnknown` | `Pending` | The namespace holds no Cluster of its `clusterRef`. |
| `ClusterPaused` | `Pending` or `Paused` | Its Cluster is paused; nothing more of it starts until the Cluster is unpaused. |
| `NoSecrets` | `Pending` | The cluster's secrets store cannot be read; the controller reads it again after `--retry-interval`. |
| `Running` | `Running` | It holds the cluster's Lease and acts. |
| `Guard` | `Paused` | A rotation's finish waits at the [guards](../concepts/finish-guards.md) the message names. |
| `GuardOverdue` | `Paused` | As `Guard`, and a guard has held longer than its flavor expects. |
| `RetryWait` | `Paused` | An attempt failed; the controller tries again after `--run-retry`. |
| `Succeeded` | `Succeeded` | It is done; the message says what it did. |
| `Ended` | `Succeeded` | The store no longer records its rotation, which ended outside the Operation. |
| `Failed` | `Failed` | It was refused; the message says why. |

### Stale

Whether the outputs of a flavor operation with `derivesFrom` are current, as
[Stale outputs](../concepts/stale-outputs.md) describes.

| Status | Reason | Meaning |
|---|---|---|
| `False` | `Current` | The outputs were made from the materials as the store holds them. |
| `True` | `MaterialsChanged` | A material changed; the refresh waits for the cluster's Lease. |
| `True` | `Refreshing` | The controller runs the operation again under the cluster's Lease. |
| `True` | `RefreshFailed` | The refresh failed; the controller tries again after `--run-retry`. |
| `True` | `NotRefreshable` | The cluster's images no longer declare the operation, its outputs as the spec maps them, or its `derivesFrom`. The controller does not try again. |

## ProvisionClass

### Ready {#provisionclass-ready}

Whether the class's graph compiles, as [Provisioning](../concepts/provisioning.md) describes.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Compiled` | The graph compiles and keeps the controller's rules. |
| `False` | `KindNotServed` | The API server does not serve a kind the class names yet, as before its CRD is installed. The controller compiles the class again every `--retry-interval`. |
| `False` | `CompileFailed` | Any other compile error. The message names the rule the class breaks. |

### Permitted

Whether the controller may make and read every object the class names.

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Permitted` | The controller holds every verb it needs: `get`, `create`, `patch`, `update` and `delete` on a template's resource, `get`, `list` and `watch` on an externalRef's. |
| `False` | `NotPermitted` | The message lists each missing verb as `<verb> <group>/<resource>`. The controller checks again every `--retry-interval`. |

## Provision

### Ready {#provision-ready}

Where a Provision is. While it is not `True`, the controller evaluates the Provision every 10
seconds, because it watches none of the objects a class makes; once it is `True`, every
`--provision-resync`. A change of an object its class reads through an `externalRef` evaluates it
at once.

| Status | Reason | Meaning |
|---|---|---|
| `False` | `ClassNotReady` | The class is missing, or its `Ready` condition is not `True`. |
| `False` | `NoPool` | The MachinePool of `poolRef` does not exist. |
| `False` | `ValuesInvalid` | `values` do not keep the class's schema. |
| `False` | `GraphFailed` | The graph could not be rendered, or an object not be applied or removed. |
| `False` | `Conflict` | An object of a name the graph renders, or of an entry being removed, exists and is not the Provision's: the Provision did not make it, or it replaced an object the Provision made. The message names each and says which. Removal waits on such an object, also for a deleted Provision, until someone deletes it. |
| `False` | `Pending` | Resources wait for data, such as a load balancer's address, or for their `readyWhen`. The message names them. |
| `False` | `Removing` | Objects that left the graph, or of a deleted Provision, are being removed. |
| `False` | `Replacing` | A member is being replaced. The message names it, the reason and how its replacement stands, as `replacing prod-workers-64jb9 (evacuating from chalkos-e2e-worker3): prod-workers-94255 joins`. While the replacement's Machine does not exist yet, the message ends in `is being made`. |
| `False` | `Joining` | Members' Machines do not run yet. The message counts them, as `1 of 2 members run`. |
| `True` | `Provisioned` | Every object of the graph is applied, and every member runs. |
