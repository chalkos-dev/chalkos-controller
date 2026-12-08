---
title: "How the controller keeps secrets and reaches nodes"
description: "Where the chalkos controller keeps a fleet's secrets, what it reads from installed nodes into their Machines, and how it installs and trusts a node that waits in maintenance mode"
---

# How the controller keeps secrets and reaches nodes

The controller reaches nodes with the fleet's secrets, as chalkctl does with its secrets file. This
page describes where the controller keeps them, what it reads from installed nodes, and how it
installs a node that waits in maintenance mode.

## The secrets store

A fleet's secrets are what chalkctl keeps in its secrets file: the OS CA, the recovery secret,
each cluster's node CA and the materials its images declare. The controller keeps the same file,
unencrypted, in a Kubernetes Secret of the fleet's namespace under the key `secrets.json`. That
Secret is the fleet's secrets store.

`spec.secrets.secretRef` names the Secret. Without `spec.secrets`, the controller creates one
named `<fleet>-secrets` with a new OS CA, as `chalkctl gen secrets` does for a new fleet. The
Secret has the type `fleet.chalkos.dev/secrets` and the label `fleet.chalkos.dev/fleet: <fleet>`:

```text
$ kubectl get secret -n fleet-site -l fleet.chalkos.dev/fleet=site
NAME           TYPE                        DATA   AGE
site-secrets   fleet.chalkos.dev/secrets   1      2m
$ kubectl get fleet site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
the secrets store site-secrets holds every cluster of the fleet and the materials their images declare
```

### Keeping the store in step

The controller keeps the store in step with the fleet, as `chalkctl secrets sync` does, each time
it reconciles the Fleet:

- It adds each cluster the store lacks, with a node CA of its own.
- It generates every material a cluster's images declare that the store lacks.
- It marks orphaned a material that no image of its cluster declares any more, and keeps it.

It never replaces or removes a value, and it keeps a cluster that left the fleet. To remove
orphaned materials, run `chalkctl secrets prune` against the file.

Each write moves the file's `storeVersion` on. A write fails when the Secret changed since the
controller read it; the controller then reads the Secret again and retries. Right before a write
it reads the Fleet again too, and writes nothing when the Fleet was paused or changed meanwhile. A Fleet event records
each write with the names of the materials it changed, never their values:

```text
$ kubectl events -n fleet-site --for fleet/site
LAST SEEN   TYPE     REASON           OBJECT       MESSAGE
2m          Normal   SecretsCreated   Fleet/site   created the secrets store site-secrets with a new OS CA and the clusters edge
5s          Normal   SecretsSynced    Fleet/site   synced the secrets store site-secrets: core/nodeCA generated, core/clusterToken generated, edge/joinKey orphaned
```

To read what an image declares, the controller reads the image from its registry. When it cannot,
it still adds the cluster with its node CA, and reads the image again every `--retry-interval`
(30 seconds by default).

### A fleet that chalkctl runs

A fleet that chalkctl already runs keeps its secrets file. Put the decrypted file into a Secret and
name it in `spec.secrets.secretRef`:

```sh
age -d -i key.txt secrets.age > secrets.json
kubectl create secret generic site-secrets -n fleet-site --from-file=secrets.json
shred -u secrets.json
```

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Fleet
metadata: {name: site, namespace: fleet-site}
spec:
  secrets:
    secretRef: {name: site-secrets}
```

A Secret you name can have any type. The controller reads and writes the key `secrets.json` alone
and leaves the Secret's other keys as they are.

### Who can read the store

The store holds the OS CA's key. Whoever can read the Secret can install and administer every node
of the fleet, so grant `get` on it to the controller and the fleet's administrators alone. The
controller reads it with one `get` per reconcile. It neither lists, watches nor caches Secrets, and
never writes a value from the store into a status, an event or a log.

The controller's ClusterRole in `config/rbac/` grants `get`, `create` and `update` on Secrets.
Bound with a ClusterRoleBinding, that holds in every namespace: a rule's `resourceNames` cannot
name `<fleet>-secrets` for every fleet, and `create` takes no resource name at all. To confine
the controller to the namespaces of its fleets, bind the ClusterRole with a RoleBinding in each
of them instead:

```sh
kubectl create rolebinding chalkos-controller -n fleet-site \
  --clusterrole=chalkos-controller --serviceaccount=<namespace>:<service account>
```

The controller still lists and watches the fleet kinds in every namespace. For that, copy those
rules into a ClusterRole of their own and bind it with a ClusterRoleBinding.

The controller takes no Secret named `<fleet>-secrets` that it did not create: one without the
type `fleet.chalkos.dev/secrets` and the label `fleet.chalkos.dev/fleet: <fleet>` turns
`SecretsReady` to `False` with reason `SecretsInvalid`, and the controller leaves it as it is.
To use such a Secret as the store, name it in `spec.secrets.secretRef`.

### Deleting a Fleet

Deleting a Fleet keeps its store: the controller creates `<fleet>-secrets` without an owner. Every
installed node trusts the OS CA in it, and a new store would leave them unreachable. Delete the
Secret yourself once the fleet's nodes are gone.

### Pausing a fleet

A paused fleet's store is read and never changed. A paused fleet without a store gets none until
it is unpaused.

### The SecretsReady condition

The Fleet's `SecretsReady` condition gives the store's state:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Synced` | The store holds every cluster and the materials their images declare. |
| `True` | `Paused` | The fleet is paused. The controller reads the store and does not change it. |
| `False` | `ImagesUnread` | An image of a cluster cannot be read, so the store lacks what it declares. The cluster and its node CA are there. The message names the image and the error. |
| `False` | `SecretNotFound` | The Secret `spec.secrets.secretRef` names does not exist. |
| `False` | `SecretsInvalid` | The Secret has no key `secrets.json` or holds a file this chalkos does not read, or a `<fleet>-secrets` exists that the controller did not create. |
| `False` | `SyncFailed` | The images declare what the store cannot take, such as two pools of one cluster whose images declare different materials, a material whose type changed, or a cluster the store holds with another flavor. |
| `False` | `Paused` | The fleet is paused and has no store, so the controller creates none. |
| `Unknown` | `BuildFailed` | The namespace's objects build no fleet. |

The controller tries again every `--retry-interval` after `ImagesUnread`, `SecretNotFound` and
`SecretsInvalid`, so a Secret created later or a registry back up is picked up without another
change. A change to the fleet's objects fixes `SyncFailed`.

```text
$ kubectl get fleet site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
Cluster edge: the image k8s-metal cannot be read: GET https://registry.site.local/v2/chalkos/k8s-metal/manifests/v1: …
```

## What the controller reads from installed nodes

For each Machine with an address, the controller dials chalkd with an admin certificate it issues
from the store's OS CA. The certificate lives for an hour and stays in the controller's memory.
The controller verifies the node's certificate with the OS CA and the cluster's node CA, for the
Machine's name, as `chalkctl status` does. It then reads the node's status into the Machine:

```yaml
status:
  phase: Running
  os:
    rootHash: 3b0c51e2…          # the image the node runs
    stagedRootHash: 8e41a0c7…    # the image it boots next, while an upgrade is staged
    desiredRootHash: 8e41a0c7…   # the image of the machine's pool
    certificateNotAfter: "2027-12-07T10:00:00Z"
    trustGeneration: 7
  config: {running: d2935c0e…, staged: d2935c0e…, desired: d2935c0e…}
  conditions:
    - {type: AddressKnown, status: "True", reason: Address}
    - {type: Installed, status: "True", reason: Installed}
    - {type: Ready, status: "True", reason: Reachable}
    - {type: UpToDate, status: "True", reason: UpToDate}
```

Nodes do not push. The controller reads every installed node again each `--observe-interval`
(2 minutes by default). `--node-call-timeout` (10 seconds) bounds one read, and
`--machine-concurrency` (4) is how many Machines the controller works on at once.

A node that does not answer is tried again after `--retry-interval` (30 seconds by default), then
after as long as it has been unreachable, so the wait doubles with each failure, up to
`--observe-interval`. A few dead nodes thus do not keep the workers from the nodes that answer.

When the controller does not reach the node, or the node answers as another node of the fleet, the
phase turns `Unreachable`, `Ready` turns `False` and `UpToDate` turns `Unknown`. `os` and
`config.running` keep what the controller read last. The next read that succeeds sets the phase
it observes again, such as `Running`:

```text
$ kubectl get cmach -n fleet-site
NAME    POOL      ADDRESS        PHASE         UP-TO-DATE   AGE
node1   servers   192.168.1.11   Running       True         3d
node2   servers   192.168.1.12   Unreachable   Unknown      3d
```

`UpToDate` compares the image and the config the node runs with its pool's image and its desired
config:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `UpToDate` | The node runs its desired config, and its pool's image once the controller has read that image. |
| `False` | `ImageDrift` | The node runs another image than its pool's. The message names both root hashes. |
| `False` | `ConfigDrift` | The node runs another config, and its pool's image once the controller has read that image. The message names both versions. |
| `Unknown` | `NotObserved` | The controller has not read the config the node runs, or its last read failed. The message names the config it last read, if any. |

[Members and desired config versions](fleet.md#members-and-desired-config-versions) lists the
reasons that leave `desired` unknown.

`Ready` says whether the controller reaches the node:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Reachable` | The node answers with its node certificate. |
| `False` | `Unreachable` | The node does not answer, or presents a certificate the fleet's CAs did not issue. The message gives the error. |
| `False` | `OtherNode` | The node at the address is another node of the fleet. |
| `False` | `Installing`, `Rebooting` and the reasons of [an install that did not happen](#installing-a-node-from-maintenance-mode) | The node says it waits in maintenance mode, and the controller installs it. |
| `False` | `SecretsBehind` | The node holds a newer trust generation than the store, so the store is an older copy. Restore the newer one. |
| `False` | `NoCluster` | The Machine's pool does not exist. |
| `False` | `NoFleet` | The namespace holds no Fleet, or several. |
| `False` | `NoSecrets` | The secrets store cannot be read. The message gives the error. |

A Machine without an address stays `Pending` with `AddressKnown=False`, reason `NoAddress`.

A node says it runs in maintenance mode over a connection the controller has not verified:
whoever answers at the address can say so. `Maintenance` therefore means that the address answers
as a node in maintenance mode, not that the Machine's node does. Before the install sends
anything, the controller pins the certificate the node presents and records its fingerprint;
[Trusting the node](#trusting-the-node) describes how.

## Installing a node from maintenance mode

A node that is not installed runs chalkd in maintenance mode. When a Machine's node answers that
way, the controller installs it, as `chalkctl install` does:

1. It dials the node and trusts the certificate the node presents, as
   [Trusting the node](#trusting-the-node) describes.
2. It writes that certificate's fingerprint to `status.os.fingerprint` and sets the phase to
   `Installing`, before the node gets anything.
3. It reads the pool's image from its registry, by the digest the Fleet's `status.images` pins,
   or resolved from its tag while none is pinned, and checks the node's documents against it:
   the Fleet's, the Cluster's, the pool's and the Machine's MachineConfigs,
   the pool's `nodeTemplate`, and Secret sources resolved from Kubernetes Secrets.
4. It reads the secrets store again and starts over if its `storeVersion` moved on meanwhile, so
   the node's certificate and trust come from the store as it is.
5. It sends the install over the pinned connection. A node that runs the installer installs the
   pool's image onto the system disk its `SystemDisk` names, and pulls it by the digest the
   controller resolved. A node that runs an image installs in place: with that image when its
   root hash is the pool's image's, without a pull, and with the pool's image by digest otherwise.

The node reboots into the installed image. Once it answers with its node certificate, the
controller reads it like any installed node and the phase turns `Running`:

```text
$ kubectl get cmach -n fleet-site -w
NAME    POOL      ADDRESS        PHASE         UP-TO-DATE   AGE
node4   servers   192.168.1.14   Pending                    1s
node4   servers   192.168.1.14   Installing                 2s
node4   servers   192.168.1.14   Running       True         2m
$ kubectl events -n fleet-site --for machine.fleet.chalkos.dev/node4
LAST SEEN   TYPE     REASON              OBJECT          MESSAGE
2m          Normal   FingerprintPinned   Machine/node4   trusted the node's certificate fingerprint 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 on first use; compare it with the node's console
2m          Normal   InstallSent         Machine/node4   the node accepted the install and reboots into the installed image
5s          Normal   Installed           Machine/node4   the node runs its installed image 3b0c51e2a7d4…
```

The controller installs nothing while the Fleet or the Cluster has `paused: true`; the Machine
stays in `Maintenance` with `Installed=False, reason Paused`. It never wipes a disk: the installer
takes an empty disk or continues an earlier install of the same node. Installs of different
Machines run side by side, up to `--machine-concurrency`. Each may take up to `--install-timeout`
(30 minutes) and holds one of those workers meanwhile.

An install that does not happen sets `Installed=False` with a reason, and a `Warning` event
`InstallFailed` when the reason is new. Neither message holds the value of a Secret of the node's
config: each such value is replaced with `<redacted>`, as it is and as Go and JSON escape it
inside quotes, as a multi-line key appears in an error. Warnings of the install's preflight, events
`InstallWarning`, are scrubbed the same way.

The controller tries a passing failure again after `--retry-interval`, then, while the reason
stays the same, after as long as the node has not been installed, up to `--observe-interval`. It
tries one that stands, with phase `Failed`, every `--observe-interval`, so a fixed MachineConfig
is picked up without touching the Machine:

| Reason | Stands | Meaning |
|---|---|---|
| `Unreachable` | no | The node does not answer. The phase turns `Unreachable`. |
| `NormalMode` | no | The node answered in normal mode, as right after it rebooted into an install. The phase stays as it was; the next read observes the node. |
| `FingerprintMismatch` | yes | The node presents another certificate than `spec.fingerprint` names. Nothing was sent. |
| `OSCARefused` | yes | The node's image, or the pool's, trusts another OS CA than the secrets store. Build the image again with the store's OS CA. |
| `NameNotIssuable` | yes | The machine's name is retired, or its cutoff lies ahead. Give the machine a new name. |
| `ConfigFailed` | yes | The node's config does not build. |
| `ImageUnreadable` | no | The pool's image cannot be read from its registry. |
| `PlatformMismatch` | yes | The node runs an image of another platform than its pool's image. |
| `SecretsMissing` | no | The pool's image declares materials the store lacks; the Fleet reconciler adds them. |
| `ConfigRefused` | yes | The pool's image refuses the node's config. The message says why. |
| `PasswordFallback` | yes | The node's storage falls back to a password, which the controller cannot ask for. Use the fallback `recovery-key` or `none`, or install the node with `chalkctl install`. |
| `StoreChanged` | no | The secrets store moved on while the install was prepared. |
| `InstallFailed` | no | The node failed the install, such as an installer that finds the system disk holding another node; the controller never wipes it. The next attempt continues the install. |
| `BuildFailed` | no | The namespace's objects build no fleet. |
| `NotInCluster` | yes | The machine is no node of its pool's cluster. |

## Trusting the node

A node in maintenance mode has no node certificate yet. It serves a self-signed certificate and
shows that certificate's fingerprint on its console. The controller trusts the node in one of two
ways, the same two as `chalkctl install`.

Without `spec.fingerprint`, the controller trusts the node on first use, as
`chalkctl install --insecure` does. It accepts the certificate the node presents, pins the
connection to it and sends the install over that connection alone. It records the fingerprint in
`status.os.fingerprint` with a `FingerprintPinned` event before it sends anything. Compare it with
the console afterwards:

```text
$ kubectl get cmach node4 -n fleet-site -o jsonpath='{.status.os.fingerprint}'
9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08
```

The node makes a new certificate each time it boots in maintenance mode. When a later attempt
meets another fingerprint, the controller records the new one and emits a `FingerprintChanged`
warning that names both, and installs all the same. It does this on every attempt, as each
`chalkctl install --insecure` does.

With `spec.fingerprint`, the controller installs the node only if its certificate has that
fingerprint, as `chalkctl install --fingerprint` does. Read the fingerprint off the console and put
it in the Machine, or in the pool's entry for the machine:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: servers, namespace: fleet-site}
spec:
  clusterRef: {name: site}
  imageName: node-metal
  machines:
    node4:
      address: 192.168.1.14
      fingerprint: "sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
```

The fingerprint may carry `sha256:`, colons and upper-case letters, as consoles and tools print it.
The controller pins its first connection to that fingerprint, so a node that presents another
certificate fails the TLS handshake and gets no call at all. A mismatch turns the Machine `Failed`
with reason `FingerprintMismatch`, and the message names the fingerprint the node presented; after
a reboot, read the new fingerprint off the console. A match records a `FingerprintVerified`
event.

An image built with the fleet's OS CA (`osCA` of `mkImages`) adds the other direction: in
maintenance mode it accepts only clients with a certificate of that CA, so only the controller,
or someone with the secrets, can install it. It does not make the node's own certificate
verifiable, so the controller pins and records the fingerprint for such an image too. A
controller-made store has a new OS CA; build such images from it.

The admin certificate the controller presents is issued from the store for one reconcile, lives
an hour and stays in the controller's memory. The install, with the node's certificate, key and
materials, goes only over the connection pinned to the recorded fingerprint.
