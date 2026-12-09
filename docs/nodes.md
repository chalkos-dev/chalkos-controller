---
title: "How the controller keeps secrets and reaches nodes"
description: "Where the chalkos controller keeps a cluster's secrets, what trust it reports, what it reads from installed nodes into their Machines, and how it installs and trusts a node that waits in maintenance mode"
---

# How the controller keeps secrets and reaches nodes

The controller reaches a cluster's nodes with the cluster's secrets, as chalkctl does with its
secrets file. This page describes where the controller keeps them, what trust it reports, what it
reads from installed nodes, and how it installs a node that waits in maintenance mode.

## The secrets store

A cluster's secrets are what chalkctl keeps in the cluster's secrets file: the cluster CA, its node
issuer, the recovery secret, the signed revocation lists and the materials the cluster's images
declare. Each cluster has a file of its own, and no two clusters share a CA. The controller keeps
the same file, unencrypted, in a Kubernetes Secret of the cluster's namespace under the key
`secrets.json`. That Secret is the cluster's secrets store.

`spec.secrets.secretRef` on the Cluster names the Secret. Without `spec.secrets`, the controller
creates one named `<cluster>-secrets` with a new cluster CA, as `chalkctl gen secrets --cluster`
does for a new cluster. The Secret has the type `fleet.chalkos.dev/secrets` and the label
`fleet.chalkos.dev/cluster: <cluster>`:

```text
$ kubectl get secret -n fleet-site -l fleet.chalkos.dev/cluster
NAME           TYPE                        DATA   AGE
core-secrets   fleet.chalkos.dev/secrets   1      2m
edge-secrets   fleet.chalkos.dev/secrets   1      2m
$ kubectl get cluster core -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
the secrets store core-secrets holds the materials the cluster's images declare
```

### Keeping the store in step

The controller keeps the store in step with the cluster, as `chalkctl secrets sync` does, each
time it reconciles the Cluster:

- It generates every material the cluster's images declare that the store lacks.
- It marks orphaned a material that no image of the cluster declares any more, and keeps it.

It never replaces or removes a value. To remove orphaned materials, run `chalkctl secrets prune`
against the file.

Each write moves the file's `storeVersion` on. A write fails when the Secret changed since the
controller read it; the controller then reads the Secret again and retries. Right before a write
it reads the Cluster again too, and writes nothing when the Cluster was paused or changed
meanwhile. A Cluster event records each write with the names of the materials it changed, never
their values:

```text
$ kubectl events -n fleet-site --for cluster.fleet.chalkos.dev/core
LAST SEEN   TYPE     REASON           OBJECT         MESSAGE
2m          Normal   SecretsCreated   Cluster/core   created the secrets store core-secrets with a new cluster CA
5s          Normal   SecretsSynced    Cluster/core   synced the secrets store core-secrets: clusterToken generated, joinKey orphaned
```

To read what an image declares, the controller reads the image from its registry. When it cannot,
it still creates the store with its cluster CA and node issuer, and reads the image again every
`--retry-interval` (30 seconds by default).

### A cluster that chalkctl runs

A cluster that chalkctl already runs keeps its secrets file. Put the decrypted file into a Secret
and name it in the Cluster's `spec.secrets.secretRef`:

```sh
age -d -i key.txt core.age > secrets.json
kubectl create secret generic core-secrets -n fleet-site --from-file=secrets.json
shred -u secrets.json
```

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: core, namespace: fleet-site}
spec:
  secrets:
    secretRef: {name: core-secrets}
```

The file must be the secrets file of that cluster: one of another cluster turns `SecretsReady` to
`False` with reason `SecretsInvalid`. A Secret you name can have any type. The controller reads and
writes the key `secrets.json` alone and leaves the Secret's other keys as they are.

### Who can read the store

The store holds the cluster CA's key. Whoever can read the Secret can install and administer every
node of the cluster, so grant `get` on it to the controller and the cluster's administrators
alone. The controller reads it with one `get` per reconcile. It neither lists, watches nor caches
Secrets, and never writes a value from the store into a status, an event or a log.

The controller's ClusterRole in `config/rbac/` grants `get`, `create` and `update` on Secrets.
With `get`, the controller can read any Secret whose name it knows in a namespace its binding
reaches. Bound with a ClusterRoleBinding, that holds in every namespace: a rule's `resourceNames`
cannot name `<cluster>-secrets` for every cluster, and `create` takes no resource name at all. To
confine the controller to the namespaces of its clusters, bind the ClusterRole with a RoleBinding
in each of them instead:

```sh
kubectl create rolebinding chalkos-controller -n fleet-site \
  --clusterrole=chalkos-controller --serviceaccount=<namespace>:<service account>
```

The controller still lists and watches the `fleet.chalkos.dev` kinds in every namespace. For that,
copy those rules into a ClusterRole of their own and bind it with a ClusterRoleBinding.

The controller takes no Secret named `<cluster>-secrets` that it did not create: one without the
type `fleet.chalkos.dev/secrets` and the label `fleet.chalkos.dev/cluster: <cluster>` turns
`SecretsReady` to `False` with reason `SecretsInvalid`, and the controller leaves it as it is.
To use such a Secret as the store, name it in `spec.secrets.secretRef`.

### Deleting a Cluster

Deleting a Cluster keeps its store: the controller creates `<cluster>-secrets` without an owner.
Every installed node of the cluster trusts the cluster CA in it, and a new store would leave them
unreachable. Delete the Secret yourself once the cluster's nodes are gone.

### Pausing a cluster

The controller does not sync a paused cluster's store. A paused cluster without a store gets none
until it is unpaused. The cluster's [Operations](operations.md#how-operations-and-runs-share-a-cluster)
wait for the unpause too, so no rotation or revocation the controller starts writes the store while
the pause lasts. The job of an Operation that holds the Lease when the pause begins goes on until
it ends, and nothing of the Operation starts after it until the unpause.

### The SecretsReady condition

The Cluster's `SecretsReady` condition gives the store's state:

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
`SecretsInvalid`, so a Secret created later or a registry back up is picked up without another
change. A change to the cluster's objects fixes `SyncFailed`.

```text
$ kubectl get cluster core -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
the image k8s-metal cannot be read: GET https://registry.site.local/v2/chalkos/k8s-metal/manifests/v1: …
```

## The trust status

The Cluster's `status.trust` shows the trust the store records, with nothing secret in it. The
controller writes it each time it reads the store, so it follows a sync, a rotation or a
revocation that chalkctl, a run or an Operation writes into the store:

```yaml
status:
  trust:
    generation: 4
    caFingerprints: [5c1f0a7e9b3d…]
    revocationsVersion: 2
    revoked:
      - {name: node7, issuedBefore: "2026-12-01T10:00:00Z", reason: decommissioned}
    retired: [node9]
    expiries:
      - {target: core/ca, notAfter: "2036-12-08T10:00:00Z", renewAt: "2033-08-08T10:00:00Z"}
      - {target: core/node-issuer, notAfter: "2031-12-08T10:00:00Z", renewAt: "2030-04-08T10:00:00Z"}
```

| Field | Meaning |
|---|---|
| `generation` | The trust generation, which every change of the lists or the cluster's CAs moves on. A Machine's `status.os.trustGeneration` is the one its node holds. |
| `caFingerprints` | The fingerprints of the cluster CAs nodes trust, the one that issues first. A rotation of the cluster CA lists two. |
| `revocationsVersion`, `revoked` | The version of the revocation list, and each revoked name with its cutoff. |
| `retired` | The names retired for good, which are never issued again. |
| `pending` | Revocations the cluster's flavor has not taken yet. The next run or Operation takes them, or the [maintenance job](runs.md#maintenance-jobs) `revocations`. |
| `rotation` | The rotation the store records, if one runs: its target, phase and start. [Rotations](operations.md#rotations) describes how an Operation runs one. |
| `expiries` | When the cluster CA, the node issuer and each CA material the cluster's images declare expire, and from when their rotation is due. |

`kubectl get cluster -o wide` shows the generation in the `TRUST` column. A store the controller
cannot read leaves `status.trust` as it was; `SecretsReady` says why.

## What the controller reads from installed nodes

For each Machine with an address, the controller reads the store of the Cluster its `clusterRef`
names, and dials chalkd with an admin certificate it issues from the store's cluster CA. The
certificate lives for an hour and stays in the controller's memory. The controller verifies the
node's certificate with the cluster CA, for the Machine's name, as `chalkctl status` does. It then reads the node's status into the Machine:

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
(2 minutes by default). `--node-call-timeout` (10 seconds) bounds one read, and
`--machine-concurrency` (4) is how many Machines the controller works on at once.

A node that does not answer is tried again after `--retry-interval` (30 seconds by default), then
after as long as it has been unreachable, so the wait doubles with each failure, up to
`--observe-interval`. A few dead nodes thus do not keep the workers from the nodes that answer.

When the controller does not reach the node, or the node answers as another node of the cluster, the
phase turns `Unreachable`, `Ready` turns `False` and `UpToDate` turns `Unknown`. `os` and
`config.running` keep what the controller read last. The next read that succeeds sets the phase
it observes again, such as `Running`:

```text
$ kubectl get cmach -n fleet-site
NAME    CLUSTER   POOL      ADDRESS        PHASE         UP-TO-DATE   AGE
node1   site      servers   192.168.1.11   Running       True         3d
node2   site      servers   192.168.1.12   Unreachable   Unknown      3d
```

`UpToDate` compares the image and the config the node runs with its pool's image and its desired
config:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `UpToDate` | The node runs its desired config, and its pool's image once the controller has read that image. |
| `False` | `ImageDrift` | The node runs another image than its pool's. The message names both root hashes. |
| `False` | `ConfigDrift` | The node runs another config, and its pool's image once the controller has read that image. The message names both versions. |
| `Unknown` | `NotObserved` | The controller has not read the config the node runs, or its last read failed. The message names the config it last read, if any. |

[Members and desired config versions](clusters.md#members-and-desired-config-versions) lists the
reasons that leave `desired` unknown.

`Ready` says whether the controller reaches the node:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Reachable` | The node answers with its node certificate. |
| `False` | `Unreachable` | The node does not answer. The message gives the error. |
| `False` | `OtherNode` | The node at the address is another node of the cluster. |
| `False` | `UnknownIdentity` | The Machine ran as an installed node, and the server at its address now presents a certificate the cluster CA did not issue. The message names the certificate's issuer and fingerprint. The controller sends it no install while `spec.fingerprint` is unset. |
| `False` | `Installing`, `Rebooting` and the reasons of [an install that did not happen](#installing-a-node-from-maintenance-mode) | The node says it waits in maintenance mode, or presents a certificate the cluster CA did not issue, and the controller installs it. |
| `False` | `SecretsBehind` | The node holds a newer trust generation than the store, so the store is an older copy. Restore the newer one. |
| `False` | `NoCluster` | The Cluster the Machine's `clusterRef` names does not exist. |
| `False` | `NoSecrets` | The cluster's secrets store cannot be read. The message gives the error. |

A Machine without an address stays `Pending` with `AddressKnown=False`, reason `NoAddress`.

A node says it runs in maintenance mode over a connection the controller has not verified:
whoever answers at the address can say so. A node whose image carries a Bootstrap CA refuses
even that call to the admin certificate, so the controller tries to install a node that presents
a certificate the cluster CA did not issue. A server that is no node in maintenance mode then
fails the install with `Unreachable` or `BootstrapRefused`. `Maintenance` therefore means that the
address answers as a node in maintenance mode, not that the Machine's node does. Before the
install sends anything, the controller pins the certificate the node presents and records its
fingerprint; [Trusting the node](#trusting-the-node) describes how.

The controller takes that path only for a Machine that never ran as an installed node, one whose
`status.os` holds no `rootHash` from an earlier read. At the address of an installed node, a
server that presents a certificate the cluster CA did not issue could be another machine waiting
for the node's credentials. The controller sends it no install and sets the phase to
`Unreachable` with `Ready=False`, reason `UnknownIdentity`, and a `Warning` event of that reason:

```text
$ kubectl get cmach node4 -n fleet-site \
    -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
the server at 192.168.1.14, the address of an installed node, presents a certificate of fingerprint
4e07408562bedb8b60ce05c1decfe3ad16b72230967de01f640b7e4729b49fce issued by chalkd, which the
cluster CAs did not issue; the controller sends it no install, since another server would get the
node's credentials. If the node was wiped and waits in maintenance mode, set spec.fingerprint to
the fingerprint its console shows
```

To install a wiped node again, read the fingerprint off its console and set `spec.fingerprint`.
The controller then pins the first connection to that certificate, as
[Trusting the node](#trusting-the-node) describes, so a server that presents another one gets
nothing and fails the install with `FingerprintMismatch`. A node that says it waits in
maintenance mode, over a connection the cluster CA does not verify, is installed as before.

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
$ kubectl get cmach -n fleet-site -w
NAME    CLUSTER   POOL      ADDRESS        PHASE         UP-TO-DATE   AGE
node4   site      servers   192.168.1.14   Pending                    1s
node4   site      servers   192.168.1.14   Installing                 2s
node4   site      servers   192.168.1.14   Running       True         2m
$ kubectl events -n fleet-site --for machine.fleet.chalkos.dev/node4
LAST SEEN   TYPE     REASON              OBJECT          MESSAGE
2m          Normal   FingerprintPinned   Machine/node4   trusted the node's certificate fingerprint 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08 on first use; compare it with the node's console
2m          Normal   InstallSent         Machine/node4   the node accepted the install and reboots into the installed image
5s          Normal   Installed           Machine/node4   the node runs its installed image 3b0c51e2a7d4…
```

The controller installs nothing while the Cluster has `paused: true`; the Machine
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
| `BootstrapRefused` | yes | The node's image, or the pool's, carries a Bootstrap CA that issued none of the client certificates the controller presents. The message names the CAs the node accepts. Add a client of one of them to the Cluster's `spec.bootstrapClients`, as [Presenting a bootstrap client](#presenting-a-bootstrap-client) shows. A node of another cluster at the address fails this way too. |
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

An image built with a Bootstrap CA (`bootstrapCA` of `mkImages`) adds the other direction: in
maintenance mode it accepts only installers whose client certificate that CA issued.
[Presenting a bootstrap client](#presenting-a-bootstrap-client) describes what the controller
presents to it. A Bootstrap CA does not make the node's own certificate verifiable, so the
controller pins and records the fingerprint for such an image too.

The admin certificate the controller presents is issued from the store for one reconcile, lives
an hour and stays in the controller's memory. The install, with the node's certificate, key and
materials, goes only over the connection pinned to the recorded fingerprint.

## Presenting a bootstrap client

A node in maintenance mode whose image carries a Bootstrap CA asks the installer for a client
certificate of that CA. When the Bootstrap CA is the cluster CA, the controller's admin
certificate serves. When the image builder keeps a Bootstrap CA of its own, the cluster needs a
bootstrap client: a client certificate of that CA, with its key.

The image builder issues one with `chalkbuild bootstrap-ca client`, which writes the certificate
and its key to one file:

```console
$ chalkbuild bootstrap-ca client --ca bootstrap/bootstrap-ca.pem --ca-key bootstrap/bootstrap-ca.key.age \
    --name prod-installer --out prod-installer.pem
wrote prod-installer.pem: bootstrap client prod-installer of acme bootstrap 2027, expires 2027-12-08
```

Store it in a `kubernetes.io/tls` Secret in the Cluster's namespace. The file holds both halves,
so it serves as `--cert` and as `--key`:

```sh
kubectl create secret tls prod-installer -n fleet-site \
  --cert=prod-installer.pem --key=prod-installer.pem
```

Name the Secret in the Cluster's `spec.bootstrapClients`:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: site, namespace: fleet-site}
spec:
  bootstrapClients:
    - secretRef: {name: prod-installer}
    - file: {path: bootstrap/prod-installer.pem}   # read by chalkctl; the controller skips it
```

Before each install, the controller reads every Secret that a `secretRef` entry names and offers
their certificates in the order of the list, with its admin certificate last. The node gets the
first certificate that one of its Bootstrap CAs issued, and any node that names no Bootstrap CA
gets the admin certificate. The controller skips `file` entries, which chalkctl reads.

The controller records which Secret the node accepted in a `BootstrapClientAccepted` event:

```text
$ kubectl events -n fleet-site --for machine.fleet.chalkos.dev/node4
LAST SEEN   TYPE     REASON                    OBJECT          MESSAGE
2m          Normal   FingerprintPinned         Machine/node4   trusted the node's certificate fingerprint 9f86d081… on first use; compare it with the node's console
2m          Normal   BootstrapClientAccepted   Machine/node4   the node accepts installers of the Bootstrap CA acme bootstrap 2027: presented the bootstrap client prod-installer of the Secret prod-installer
2m          Normal   InstallSent               Machine/node4   the node accepted the install and reboots into the installed image
```

When the node accepts none of the certificates, the Machine turns `Failed` with reason
`BootstrapRefused`, and the message names the Bootstrap CA that the node asks for:

```text
$ kubectl get cmach node5 -n fleet-site \
    -o jsonpath='{.status.conditions[?(@.type=="Installed")].message}'
the node at 192.168.1.15 refuses the controller's client certificates: the node accepts installers
of another Bootstrap CA: it accepts installers of the Bootstrap CA acme bootstrap 2037 alone, and
none of the client certificates comes from it: …; add a client of that Bootstrap CA, which
chalkbuild bootstrap-ca client issues, to the Cluster's spec.bootstrapClients as a
kubernetes.io/tls Secret
```

A Secret that is missing or holds no key pair turns the Machine `Failed` with reason
`BootstrapClientInvalid`, and one whose certificate has expired with `BootstrapClientExpired`. The
controller sends the node nothing in either case. A bootstrap client lives a year by default, so
replace it before then:

```sh
kubectl create secret tls prod-installer -n fleet-site \
  --cert=prod-installer.pem --key=prod-installer.pem --dry-run=client -o yaml | kubectl apply -f -
```

The controller does not watch these Secrets. An install that fails with `BootstrapRefused`,
`BootstrapClientInvalid` or `BootstrapClientExpired` stands, so the controller tries it again every
`--observe-interval` and reads the Secrets anew each time: a fixed Secret is picked up at the next
observe interval. A change to `spec.bootstrapClients` itself tries every Machine of the Cluster
again at once.

A node in maintenance mode has no list of revoked certificates. A bootstrap client that leaks
installs machines until it expires, and only replacing the Bootstrap CA stops it. Grant `get` on
the Secret to the controller and the image builders alone, as for the secrets store.
