---
title: "Machines"
description: "What the chalkos controller reads from installed nodes into their Machines, and how it installs and trusts a node that waits in maintenance mode"
---

# Machines

A Machine is one node of a cluster. The controller reaches each node with the cluster's secrets, as
chalkctl does with its secrets file: it reads every installed node's status into its Machine, and
installs a node that waits in maintenance mode. This page describes both, and how the controller
trusts a node it has not installed yet.

[Reading, installing and trusting nodes](course/reading-installing-and-trusting-nodes.md), a
chapter of the course, steps through a machine in maintenance mode that joins a running cluster.

## What the controller reads from installed nodes

For each Machine with an address, the controller reads the [secrets store](clusters.md#the-secrets-store)
of the Cluster its `clusterRef` names, and dials chalkd with an admin certificate it issues from
the store's cluster CA. The certificate lives for an hour and stays in the controller's memory. The
controller verifies the node's certificate with the cluster CA, for the Machine's name, as
`chalkctl status` does. It then reads the node's status into the Machine:

```yaml
status:
  phase: Running
  os:
    rootHash: 3b0c51e2…          # the image the node runs
    stagedRootHash: 8e41a0c7…    # the image it boots next, while an upgrade is staged
    desiredRootHash: 8e41a0c7…   # the image of the machine's pool
    certificateNotAfter: "2027-12-07T10:00:00Z"
    certificateRenewAt: "2027-08-07T18:00:00Z"   # two thirds into its lifetime
    trustGeneration: 7
  config: {running: d2935c0e…, staged: d2935c0e…, desired: d2935c0e…}
  conditions:
    - {type: AddressKnown, status: "True", reason: Address}
    - {type: Installed, status: "True", reason: Installed}
    - {type: Ready, status: "True", reason: Reachable}
    - {type: UpToDate, status: "True", reason: UpToDate}
```

Nodes do not push. The controller reads every installed node again each `--observe-interval`
(2 minutes by default). It also reads a cluster's nodes as soon as its [run](runs.md) ends, so
a Machine shows what the run changed without waiting for the next read. `--node-call-timeout`
(10 seconds) bounds one read, and
`--machine-concurrency` (4) is how many Machines the controller works on at once.

A node that does not answer is tried again after `--retry-interval` (30 seconds by default), then
after as long as its `Ready` condition has been `False`, so the wait doubles with each failure, up
to `--observe-interval`. A few dead nodes thus do not keep the workers from the nodes that answer.

When the controller does not reach the node, or the node answers as another node of the cluster, the
phase turns `Unreachable`, `Ready` turns `False` and `UpToDate` turns `Unknown`. `os` and
`config.running` keep what the controller read last. The next read that succeeds sets the phase
it observes again, such as `Running`:

```text
$ kubectl get cmach -n chalkos
NAME    CLUSTER   POOL      ADDRESS        PHASE         UP-TO-DATE   AGE
node1   site      servers   192.168.1.11   Running       True         3d
node2   site      servers   192.168.1.12   Unreachable   Unknown      3d
```

`UpToDate` compares the image and the config the node runs with its pool's image and its
[desired config](clusters.md#members-and-desired-config-versions). `Ready` says whether the
controller reaches the node. [Conditions](../reference/conditions.md#machine) lists the reasons of
both.

### Phases

| Phase | Meaning |
|---|---|
| `Pending` | The controller has not reached the node yet, or the Machine has no address. |
| `Maintenance` | The address answers as a node in maintenance mode. |
| `Installing` | The controller installs the node, or the node reboots into the installed image. |
| `Running` | The node runs its installed image. |
| `Updating` | A [run](runs.md) changes the node. |
| `Removing` | The Machine was deleted, and the controller [removes the node](operations.md#removing-a-node). |
| `Unreachable` | The controller does not reach the node, or another server answers at its address. |
| `Failed` | An install failed with a reason that stands. |

`status.os.certificateRenewAt` is from when the node's certificate is due for renewal;
[Maintenance jobs](maintenance-jobs.md) describes how the controller renews it.

### A server at an installed node's address

A node says it runs in maintenance mode over a connection the controller has not verified:
whoever answers at the address can say so. A node whose image carries a Bootstrap CA refuses
even that call to the admin certificate, so the controller tries to install a node that presents
a certificate the cluster CA did not issue. A server that is no node in maintenance mode then
fails the install with `Unreachable` or `BootstrapRefused`. `Maintenance` therefore means that the
address answers as a node in maintenance mode, not that the Machine's node does. Before the
install sends anything, the controller pins the certificate the node presents and records its
fingerprint, as [Trusting the node](#trusting-the-node) describes.

The controller takes that path only for a Machine that never ran as an installed node, one whose
`status.os` holds no `rootHash` from an earlier read. At the address of an installed node, a
server that presents a certificate the cluster CA did not issue could be another machine waiting
for the node's credentials. The controller sends it no install, even if it says that it runs in
maintenance mode. It sets the phase to `Unreachable` with `Ready=False`, reason
`UnknownIdentity`, and a `Warning` event of that reason:

```text
$ kubectl get cmach node4 -n chalkos \
    -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
the server at 192.168.1.14, the address of an installed node, presents a certificate of fingerprint
4e07408562bedb8b60ce05c1decfe3ad16b72230967de01f640b7e4729b49fce issued by chalkd, which the
cluster CAs did not issue; the controller sends it no install, since another server would get the
node's credentials. If the node was wiped and waits in maintenance mode, set spec.fingerprint to
the fingerprint its console shows
```

To install a wiped node again, read the fingerprint off its console and set `spec.fingerprint`.
The controller then pins the first connection to that certificate, so a server that presents
another one gets nothing and fails the install with `FingerprintMismatch`.

## Installing a node from maintenance mode

A node that is not installed runs chalkd in maintenance mode. When a Machine's node answers that
way, the controller installs it, as `chalkctl install` does:

1. It dials the node and trusts the certificate the node presents, as
   [Trusting the node](#trusting-the-node) describes.
2. It writes that certificate's fingerprint to `status.os.fingerprint` and sets the phase to
   `Installing`, before the node gets anything.
3. It reads the pool's image from its registry, by the digest the Cluster's `status.images` pins,
   or resolved from its tag while none is pinned, and checks the node's documents against it:
   the Cluster's, the pool's and the Machine's MachineConfigs, the pool's `nodeTemplate`, and
   Secret sources resolved from Kubernetes Secrets.
4. It reads the secrets store again and starts over if its `storeVersion` moved on meanwhile, so
   the node's certificate and trust come from the store as it is.
5. It sends the install over the pinned connection. A node that runs the installer installs the
   pool's image onto the system disk its `SystemDisk` names, and pulls it by the digest the
   controller resolved. A node that runs an image installs in place: with that image when its
   root hash is the pool's image's, without a pull, and with the pool's image by digest otherwise.

The node reboots into the installed image. Once it answers with its node certificate, the
controller reads it like any installed node and the phase turns `Running`:

```text
$ kubectl get cmach -n chalkos -w
NAME    CLUSTER   POOL      ADDRESS        PHASE         UP-TO-DATE   AGE
node4   site      servers   192.168.1.14                              1s
node4   site      servers   192.168.1.14   Installing                 2s
node4   site      servers   192.168.1.14   Running       True         2m
$ kubectl events -n chalkos --for machine.fleet.chalkos.dev/node4
LAST SEEN   TYPE     REASON              OBJECT          MESSAGE
2m          Normal   FingerprintPinned   Machine/node4   trusted the node's certificate fingerprint 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 on first use; compare it with the node's console
2m          Normal   InstallSent         Machine/node4   the node accepted the install and reboots into the installed image
5s          Normal   Installed           Machine/node4   the node runs its installed image 3b0c51e2a7d4…
```

The controller installs nothing while the Cluster is [paused](pause.md); the Machine stays in
`Maintenance` with `Installed=False`, reason `Paused`. It never wipes a disk: the installer takes
an empty disk or continues an earlier install of the same node. Installs of different Machines run
side by side, up to `--machine-concurrency`. Each may take up to `--install-timeout` (30 minutes)
and holds one of those workers meanwhile.

### When an install does not happen

An install that does not happen sets `Installed=False` with a reason, and a `Warning` event
`InstallFailed` when the reason is new. Neither message holds the value of a Secret of the node's
config: each such value is replaced with `<redacted>`, as it is and as Go and JSON escape it
inside quotes, as a multi-line key appears in an error. Warnings of the install's preflight, events
`InstallWarning`, are scrubbed the same way.

Some reasons pass, such as a node that does not answer, and some stand, such as a config the image
refuses. The controller tries a passing failure again after `--retry-interval`, then, while the
reason stays the same, after as long as the node has not been installed, up to
`--observe-interval`. It tries one that stands, with phase `Failed`, every `--observe-interval`, so
a fixed MachineConfig is picked up without touching the Machine.
[Conditions](../reference/conditions.md#installed) lists every reason and whether it stands.

```text
$ kubectl get cmach -n chalkos node5
NAME    CLUSTER   POOL      ADDRESS        PHASE    UP-TO-DATE   AGE
node5   site      servers   192.168.1.15   Failed                5m
$ kubectl get cmach node5 -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Installed")].reason}'
ConfigRefused
```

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
$ kubectl get cmach node4 -n chalkos -o jsonpath='{.status.os.fingerprint}'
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
metadata: {name: servers, namespace: chalkos}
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

An image built with a Bootstrap CA (`bootstrapCA` of `mkImages`) adds the other direction: in
maintenance mode it accepts only installers whose client certificate that CA issued.
[Bootstrap clients](bootstrap-clients.md) describes what the controller presents to it. A
Bootstrap CA does not make the node's own certificate verifiable, so the controller pins and
records the fingerprint for such an image too.

The admin certificate the controller presents is issued from the store for one reconcile, lives
an hour and stays in the controller's memory. The install, with the node's certificate, key and
config, goes only over the connection pinned to the recorded fingerprint.
