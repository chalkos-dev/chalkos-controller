---
title: "Clusters"
description: "How the chalkos controller builds each Cluster from its objects, creates the Machines of a pool's inline machines, computes each node's desired config, and keeps the cluster's secrets store"
---

# Clusters

The controller reads a cluster the way chalkctl does. It builds the same cluster documents with
chalkos's `pkg/fleet` package, from objects of a namespace instead of files, and keeps the
cluster's secrets in a Kubernetes Secret instead of a secrets file. This page describes how it
builds a cluster, the Machines of a pool's inline machines, each node's desired config, and the
secrets store. [Machines](machines.md) describes how it reaches and installs the nodes.

[Clusters as objects](course/clusters-as-objects.md), the first chapter of the course, shows the
objects a Cluster is built from beside the cluster files that chalkctl reads.

## One Cluster, built on its own

A namespace holds any number of Clusters. The controller builds each one from its own objects: the
Cluster, the MachinePools and Machines whose `clusterRef` names it, and the MachineConfigs that
their `configs` name. It turns each object into the document that chalkctl would read from a file:

- `paused` and `fingerprint` are left out, as only the controller reads them.
- Each `configs` entry `{name: site}` names the MachineConfig `site` of the namespace, as it names a
  MachineConfig of the cluster files in chalkctl. The node gets the MachineConfig's
  `spec.documents`, labelled `MachineConfig/site` in messages.
- A Machine that a pool created from its inline `machines` is left out, as the pool's entry
  declares it already.

Every MachinePool and every Machine names its Cluster in `clusterRef`. A Machine's `clusterRef`
cannot change once the Machine exists, and it must name the same Cluster as its pool's.

Messages name each object as `Kind/name`, where chalkctl names a file. An error of the cluster,
such as a `configs` entry whose MachineConfig does not exist or a pool whose `imageName` the
Cluster's `images` do not define, turns that Cluster `Ready=False` with reason `BuildFailed` and the
error as the message:

```text
Cluster/core: Cluster core: configs[0] names the MachineConfig core-registry, which does not exist
```

The other Clusters of the namespace are not affected:

```text
$ kubectl get clusters -n chalkos
NAME   FLAVOR   READY   PAUSED   RUN         AGE
core   k8s      False   false                3m
edge   router   True    false    Succeeded   3m
$ kubectl get cluster core -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
MachinePool/workers: MachinePool workers: imageName names node-kvm, which the images of Cluster core do not define
```

The controller builds a Cluster again after a change to the Cluster, to a MachinePool or Machine
that names it, or to any MachineConfig of the namespace. The Cluster turns ready again once it
builds.

Each Cluster is reconciled on its own, and none waits for another. A site whose router cluster
must be upgraded before the Kubernetes cluster behind it [pauses](pause.md) the second Cluster
until the first is done.

## Machines from a pool's inline machines

The controller creates one Machine for each entry of a pool's `machines`. The pool owns it, and the
controller writes its spec from the entry. It sets the Machine's `clusterRef` and the label
`fleet.chalkos.dev/cluster` to the pool's cluster. When the pool no longer lists a machine, the
controller deletes its Machine. A change to such a machine goes into the pool's entry: the
controller undoes an edit of the Machine's spec.

Every Machine of the namespace carries the label `fleet.chalkos.dev/cluster`, the cluster its
`clusterRef` names. That includes a Machine written by hand, so the label selects a cluster's
Machines:

```text
$ kubectl get cmach -n chalkos -l fleet.chalkos.dev/cluster=site
NAME    CLUSTER   POOL      ADDRESS        PHASE   UP-TO-DATE   AGE
node1   site      servers   192.168.1.11                        2m
node3   site      servers   192.168.1.13                        2m
```

The controller never takes over a Machine that the pool does not own. It creates a pool's Machine
only where none exists, and it updates one only as the pool's own, unchanged since the controller
read it. When a Machine of a listed name exists already, written by hand or owned by another pool,
the pool turns `Ready=False` with reason `MachineConflict`:

```text
$ kubectl get machinepool servers -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
the Machines node1 exist, and the pool does not own them; delete them or remove them from machines
```

That Machine is also a document of its own, so its cluster holds two declarations of one machine
and does not build. The Cluster turns `Ready=False`:

```text
Machine/node1: Machine node1: node1 is declared twice: here and in MachinePool/servers
```

Once that Machine is deleted, the pool creates its own, and the cluster builds again. Removing
the pool's owner reference from one of its Machines has the same effect.

## Members and desired config versions

For each Cluster, the controller lists its nodes in `status.members`: the machines of every pool
that names the cluster, each with its pool and address. It builds each node's config from the
documents of the cluster's, the pool's and the machine's own MachineConfigs, plus the pool's
`nodeTemplate`. It writes the version of that config to the Machine's
`status.config.desired`.

```text
$ kubectl get cluster site -n chalkos -o yaml
status:
  observedGeneration: 1
  members:
    - {name: node1, pool: servers, address: 192.168.1.11}
    - {name: node2, pool: servers, address: 192.168.1.12}
  conditions:
    - {type: Ready, status: "True", reason: Built, message: "the cluster builds, and so does each node's config"}
$ kubectl get cmach node1 -n chalkos -o jsonpath='{.status.config.desired}'
d2935c0e4b…
```

The version is the one chalkctl computes for the same documents: the SHA-256 of the documents,
with each Secret value replaced by its hash. A config that changes, in any MachineConfig of the
node or in its pool's template, changes its version.

### Secret values from Kubernetes Secrets

A Secret document can take its values from `sources` instead of `spec.data`. The controller
resolves sources of the form `kubernetes://<secret>/<key>`: the value of the key in the Kubernetes
Secret of that name in the cluster's namespace. It reads each Secret with a single `get`, and a
change to the Secret does not start a reconcile, so a changed Secret value reaches `desired` with
the next reconcile of the cluster: a change to one of its objects, or the resync every
`--observe-interval`.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: bgp, namespace: chalkos}
spec:
  documents:
    - apiVersion: chalkos.dev/v1alpha1
      kind: Secret
      metadata: {name: bgp}
      spec:
        sources: {password: kubernetes://site-bgp/password}
---
apiVersion: v1
kind: Secret
metadata: {name: site-bgp, namespace: chalkos}
stringData: {password: s3cret}
```

chalkctl's providers, `file://`, `sops://` and `age://`, read local files, which the controller does
not have. A source that names one of them, or a Secret or key the namespace lacks, leaves `desired`
empty, and the Machine's `UpToDate` condition `Unknown` with reason `SecretSources`. The controller
tries such a node again every minute, so a Secret created after the cluster's objects is picked up
without another change.

A source cannot name a Secret that holds a cluster's keys. These are the secrets store of a Cluster
in the namespace, any Secret of the type `fleet.chalkos.dev/secrets`, and a Secret that a Cluster's
`spec.bootstrapClients` names. Such a source leaves `desired` empty with the same reason, so no
node gets the keys as config.

### The desired image

The controller also reads the metadata of each pool's image, by the digest the Cluster's
`status.images` [pins](pinned-images.md), and writes the image's root hash to the Machine's
`status.os.desiredRootHash`. It reads the image as a node pulls it, through the `Mirror` and
`Registry` documents of a node's config, as [Images in an air gap](#images-in-an-air-gap)
describes. It reads each image once per architecture and reconcile, and the nodes that run it share that
read, so the documents of one node serve them all. It works on up to
`--machine-concurrency` Clusters at once, so a registry that does not answer holds up one Cluster.
An image that cannot be read leaves `desiredRootHash` as it was, and the controller tries again
every minute:

```text
$ kubectl get cmach node1 -n chalkos -o jsonpath='{.status.os.desiredRootHash}'
8e41a0c7…
```

When the controller cannot say which config a node should run, the Machine's `UpToDate` condition
is `Unknown`, and its reason says why; [Conditions](../reference/conditions.md#uptodate) lists the
reasons.

### Images in an air gap

A Cluster whose nodes reach no public registry keeps its images in a registry inside the air gap,
such as the chalkos-k8s cluster registry. The Cluster names each image by its canonical reference,
by tag or by digest, such as `ghcr.io/example/node-metal:v1`, and the nodes' config holds a
`Mirror` for the image's registry and a `Registry` for the mirror's host:

```yaml
apiVersion: oci.chalkos.dev/v1alpha1
kind: Mirror
metadata: {name: ghcr}
spec:
  registry: ghcr.io
  endpoints: ["https://[fdc8:a1b2:c3d4:ff::11]:5000/v2/ghcr.io"]
---
apiVersion: oci.chalkos.dev/v1alpha1
kind: Registry
metadata: {name: cp1-registry}
spec:
  host: "[fdc8:a1b2:c3d4:ff::11]:5000"
  ca: cluster
  clientCertificate: cluster
```

The controller reads through these documents as chalkd pulls through them: each endpoint of the
`Mirror` in order, then the registry itself. For the controller, the two `cluster` values mean:

| Field | The controller |
| --- | --- |
| `ca: cluster` | verifies the host by the Cluster's CAs from its secrets store, a new CA during a rotation too |
| `clientCertificate: cluster` | presents an admin certificate of the Cluster's CA, which it issues from the store |

A host whose `Registry` gives no password gets the credentials of the controller pod's docker
config. A host that serves plain HTTP needs `insecure: true` in its `Registry`, for the controller
as for chalkd.

The controller reads each image once per architecture and load of the cluster's objects, that is
once per reconcile or per run, through the documents of the node that reads it first. Every other
node of that architecture that runs the image gets that first result, errors included, so a node's image may be read through
another node's mirrors rather than its own. For the desired root hash, for what an image declares
for the [secrets store](#the-secrets-store), and to [pin a tag](pinned-images.md#where-a-tag-is-read)
to a digest, the first reader is the first node, by name, whose pool runs the image. With no such
node it reads from the registry alone, and over HTTPS only, because no node's `Registry` allows
plain HTTP for it. The install itself pulls through the installed node's own documents.

When every source fails, the error names each endpoint it passed over:

```text
$ kubectl get cluster core -n chalkos -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
the image node-metal cannot be read: Get "https://ghcr.io/v2/": dial tcp: lookup ghcr.io: no such host, after the mirror https://[fdc8:a1b2:c3d4:ff::11]:5000/v2/ghcr.io: …
```

chalkos's [Registries and mirrors](https://chalkos.dev/operate/registries/#verify-a-registry-by-its-own-ca)
describes the documents and what `cluster` means for chalkd and chalkctl.

## The secrets store

A cluster's secrets are what chalkctl keeps in the cluster's secrets file: the cluster CA, its node
issuer, the recovery secret, the signed revocation lists and the materials the cluster's images
declare. chalkos's [Manage secrets](https://chalkos.dev/operate/secrets/) describes the file. Each
cluster has a file of its own, and no two clusters share a CA. The controller keeps the same file,
unencrypted, in a Kubernetes Secret of the cluster's namespace under the key `secrets.json`. That
Secret is the cluster's secrets store.

`spec.secrets.secretRef` on the Cluster names the Secret. Without `spec.secrets`, the controller
creates one named `<cluster>-secrets` with a new cluster CA, as `chalkctl gen secrets --cluster`
does for a new cluster. The Secret has the type `fleet.chalkos.dev/secrets` and the label
`fleet.chalkos.dev/cluster: <cluster>`:

```text
$ kubectl get secret -n chalkos -l fleet.chalkos.dev/cluster
NAME           TYPE                        DATA   AGE
core-secrets   fleet.chalkos.dev/secrets   1      2m
edge-secrets   fleet.chalkos.dev/secrets   1      2m
$ kubectl get cluster core -n chalkos -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
the secrets store core-secrets holds the materials the cluster's images declare
```

The store holds the cluster CA's key, so whoever reads it administers every node of the cluster.
[Access](access.md#who-can-read-the-secrets-store) describes how to keep it to the controller and
the cluster's administrators.

The controller takes no Secret named `<cluster>-secrets` that it did not create: one without the
type `fleet.chalkos.dev/secrets` and the label `fleet.chalkos.dev/cluster: <cluster>` turns
`SecretsReady` to `False` with reason `SecretsInvalid`, and the controller leaves it as it is.
To use such a Secret as the store, name it in `spec.secrets.secretRef`.

### How the store is kept in step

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
$ kubectl events -n chalkos --for cluster.fleet.chalkos.dev/core
LAST SEEN   TYPE     REASON           OBJECT         MESSAGE
2m          Normal   SecretsCreated   Cluster/core   created the secrets store core-secrets with a new cluster CA
5s          Normal   SecretsSynced    Cluster/core   synced the secrets store core-secrets: clusterToken generated, joinKey orphaned
```

To read what an image declares, the controller reads the image, through the mirrors of
[Images in an air gap](#images-in-an-air-gap) when the config names any. When it cannot,
it still creates the store with its cluster CA and node issuer, and reads the image again every
`--retry-interval`. The Cluster's `SecretsReady` condition gives the store's state;
[Conditions](../reference/conditions.md#secretsready) lists its reasons:

```text
$ kubectl get cluster core -n chalkos -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
the image k8s-metal cannot be read: GET https://registry.site.local/v2/chalkos/k8s-metal/manifests/v1: …
```

The controller does not sync a [paused](pause.md) cluster's store, and creates none for a paused
cluster without one.

### Bringing a chalkctl secrets file

A cluster that chalkctl already runs keeps its secrets file. Put the decrypted file into a Secret
and name it in the Cluster's `spec.secrets.secretRef`:

```sh
age -d -i key.txt core.age > secrets.json
kubectl create secret generic core-secrets -n chalkos --from-file=secrets.json
shred -u secrets.json
```

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: core, namespace: chalkos}
spec:
  secrets:
    secretRef: {name: core-secrets}
```

The file must be the secrets file of that cluster: one of another cluster turns `SecretsReady` to
`False` with reason `SecretsInvalid`. A Secret you name can have any type. The controller reads and
writes the key `secrets.json` alone and leaves the Secret's other keys as they are.
[Pause](pause.md#working-on-a-cluster-with-chalkctl) describes how to take the file out again for
chalkctl.

### Deleting a Cluster

Deleting a Cluster keeps its store: the controller creates `<cluster>-secrets` without an owner.
Every installed node of the cluster trusts the cluster CA in it, and a new store would leave them
unreachable. Delete the Secret yourself once the cluster's nodes are gone.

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
| `pending` | Revocations the cluster's flavor has not taken yet. The next run or Operation takes them, or the [maintenance job](maintenance-jobs.md) `revocations`. |
| `rotation` | The rotation the store records, if one runs: its target, phase and start. [Operations](operations.md#rotations) describes how an Operation runs one. |
| `expiries` | When the cluster CA, the node issuer and each CA material the cluster's images declare expire, and from when their rotation is due. |

`kubectl get cluster -o wide` shows the generation in the `TRUST` column. A store the controller
cannot read leaves `status.trust` as it was; `SecretsReady` says why.
