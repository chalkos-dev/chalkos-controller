---
title: "How the controller builds a cluster"
description: "How the chalkos controller builds each Cluster from the objects that name it, creates Machines from a pool's inline machines, and computes each Machine's desired config version"
---

# How the controller builds a cluster

The controller reads a cluster the way chalkctl does. It builds the same cluster documents with
chalkos's fleet package. The documents come from objects of a namespace instead of files.
[How the controller keeps secrets and reaches nodes](nodes.md) describes what it does with the
nodes.

## One Cluster, built on its own

A namespace holds any number of Clusters. The controller builds each one from its own objects: the
Cluster, the MachinePools and Machines whose `clusterRef` names it, and the MachineConfigs that
their `files` name. It turns each object into the document that chalkctl would read from a file:

- `paused` and `fingerprint` are left out, as only the controller reads them.
- Each `files` entry `{machineConfigRef: {name: site}}` becomes the name `MachineConfig/site`. The
  controller reads that name as one config file, which holds the MachineConfig's
  `spec.documents`.
- A Machine that a pool created from its inline `machines` is left out, as the pool's entry
  declares it already.

Every MachinePool and every Machine names its Cluster in `clusterRef`. A Machine's `clusterRef`
cannot change once the Machine exists, and it must name the same Cluster as its pool's.

Messages name each object as `Kind/name`, where chalkctl names a file. A `files` entry whose
MachineConfig does not exist fails that node's config:

```text
node node2: MachineConfig/node2 names no MachineConfig
```

An error of the cluster as a whole, such as a pool whose `imageName` the Cluster's `images` do not
define, turns that Cluster `Ready=False` with reason `BuildFailed` and the error as the message.
The other Clusters of the namespace are not affected:

```text
$ kubectl get clusters -n fleet-site
NAME   FLAVOR       READY   PAUSED   RUN         AGE
core   kubernetes   False   false                3m
edge   router       True    false    Succeeded   3m
$ kubectl get cluster core -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
MachinePool/workers: MachinePool workers: imageName names node-kvm, which the images of Cluster core do not define
```

The controller builds a Cluster again after a change to the Cluster, to a MachinePool or Machine
that names it, or to any MachineConfig of the namespace. The Cluster turns ready again once it
builds.

Each Cluster is reconciled on its own, and none waits for another. A site whose router cluster
must be upgraded before the Kubernetes cluster behind it pauses the second Cluster until the
first is done.

## Machines from a pool's inline machines

The controller creates one Machine for each entry of a pool's `machines`. The pool owns it, and the
controller applies its spec from the entry with server-side apply as the field manager
`chalkos-controller`. It sets the Machine's `clusterRef` and the label `fleet.chalkos.dev/cluster`
to the pool's cluster. When the pool no longer lists a machine, the controller deletes its Machine.

Every Machine of the namespace carries the label `fleet.chalkos.dev/cluster`, the cluster its
`clusterRef` names. That includes a Machine written by hand, so the label selects a cluster's
Machines:

```text
$ kubectl get cmach -n fleet-site -l fleet.chalkos.dev/cluster=site
NAME    CLUSTER   POOL      ADDRESS        PHASE   UP-TO-DATE   AGE
node1   site      servers   192.168.1.11                        2m
node3   site      servers   192.168.1.13                        2m
```

The controller never takes over a Machine that the pool does not own. When a Machine of a listed
name exists already, written by hand or owned by another pool, the pool turns `Ready=False`:

```text
$ kubectl get machinepool servers -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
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
$ kubectl get cluster site -n fleet-site -o yaml
status:
  observedGeneration: 1
  members:
    - {name: node1, pool: servers, address: 192.168.1.11}
    - {name: node2, pool: servers, address: 192.168.1.12}
  conditions:
    - {type: Ready, status: "True", reason: Built, message: "the cluster builds, and so does each node's config"}
$ kubectl get cmach node1 -n fleet-site -o jsonpath='{.status.config.desired}'
d2935c0e4b…
```

The version is the one chalkctl computes for the same documents: the SHA-256 of the documents,
with each Secret value replaced by its hash. A config that changes, in any MachineConfig of the
node or in its pool's template, changes its version.

A Secret document can take its values from `sources` instead of `spec.data`. The controller
resolves sources of the form `kubernetes://<secret>/<key>`: the value of the key in the Kubernetes
Secret of that name in the cluster's namespace. It reads each Secret with a single `get`, and a
change to the Secret does not start a reconcile, so a changed Secret value reaches `desired` with
the next reconcile of the cluster: a change to one of its objects, or the resync every
`--observe-interval`.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: bgp, namespace: fleet-site}
spec:
  documents: |
    apiVersion: chalkos.dev/v1alpha1
    kind: Secret
    metadata: {name: bgp}
    spec:
      sources: {password: kubernetes://site-bgp/password}
---
apiVersion: v1
kind: Secret
metadata: {name: site-bgp, namespace: fleet-site}
stringData: {password: s3cret}
```

chalkctl's providers, `file://`, `sops://` and `age://`, read local files, which the controller does
not have. A source that names one of them, or a Secret or key the namespace lacks, leaves `desired`
empty with the reason `SecretSources`. The controller tries such a node again every minute, so a
Secret created after the cluster's objects is picked up without another change.

The controller also reads the metadata of each pool's image from its registry, by the digest the
Cluster's `status.images` pins as [Pinned images](runs.md#pinned-images) describes, and writes the
image's root hash to the Machine's `status.os.desiredRootHash`. It reads each image once per
reconcile, and works on up to `--machine-concurrency` Clusters at once, so a registry that does
not answer holds up one Cluster. An image that cannot be read leaves `desiredRootHash` as it was,
and the controller tries again every minute:

```text
$ kubectl get cmach node1 -n fleet-site -o jsonpath='{.status.os.desiredRootHash}'
8e41a0c7…
```

When the controller cannot say which config a node should run, the Machine's `UpToDate` condition
is `Unknown`, and its reason says why:

| Reason | Meaning |
|---|---|
| `SecretSources` | A Secret source of the config does not resolve: it names a provider other than `kubernetes://` or a Secret or key the namespace lacks, or the Secret cannot be read. The message names the source and the error, and `desired` stays empty. |
| `NodeConfigFailed` | The node's config does not build. The message gives the error, and the Cluster turns `Ready=False` with the same reason. |
| `BuildFailed` | The cluster's objects do not build it. `desired` keeps the last version the controller computed. |
| `NotInCluster` | The machine is no node of its cluster, as when its pool no longer lists it. `desired` keeps the last version the controller computed. |
