---
title: "Kinds"
description: "The fleet.chalkos.dev/v1alpha1 kinds the chalkos controller serves: Fleet, Cluster, MachinePool, Machine and MachineConfig, with one example each"
---

# Kinds

The controller serves five kinds in the API group `fleet.chalkos.dev`, version `v1alpha1`. All five
are namespaced. Fleet, Cluster, MachinePool and Machine have the same fields as the fleet documents
that chalkctl reads, so a fleet means the same in both tools. The controller adds a few fields of
its own, such as `paused`.

Three things differ, because the controller reads nothing from local files:

- `files` takes `{machineConfigRef: {name: …}}` entries, each naming a MachineConfig in the same
  namespace, where chalkctl takes file paths.
- An image source is `oci` alone; chalkctl also takes an image build's `directory`.
- `secrets` is `secretRef` alone; chalkctl also takes a secrets `file`.

A namespace holds one fleet: one Fleet, and the Clusters, MachinePools, Machines and
MachineConfigs of that fleet. A second fleet goes into a namespace of its own.

The controller creates the Machines of a pool's inline machines, and writes each cluster's members
and each machine's desired config version; [How the controller reads a fleet](fleet.md) describes
how. It keeps each fleet's secrets in a Kubernetes Secret, which
[How the controller keeps secrets and reaches nodes](nodes.md) describes along with what it reads
from installed nodes. The CRDs are in `config/crd/`, and `kubectl apply -f config/crd/`
installs them. The controller's ClusterRole is in `config/rbac/`. The [API reference](reference/api.md)
lists every field of the five kinds.

| Kind | Holds | Status |
|---|---|---|
| Fleet | the image catalogue, the documents every node gets, where secrets are | pinned images, conditions |
| Cluster | the flavor, dependencies, the documents its nodes get, run defaults | members, last run, conditions |
| MachinePool | the image and documents of part of a cluster, a per-node template, inline machines | conditions |
| Machine | one node: its pool, address, facts and own documents | phase, OS, config versions, place in a run, conditions |
| MachineConfig | config documents as multi-document YAML | none |

`kubectl get chalkos` lists the objects of every kind. `cmach` is the short name of Machine.

Cluster API also has kinds named Cluster, Machine and MachinePool. On a management cluster that
runs both, `kubectl get machines` may pick either group, so name the group in full, as in
`kubectl get machines.fleet.chalkos.dev`, or use `kubectl get chalkos` or `cmach`.

## Fleet

A Fleet names the images its nodes run, the documents every node gets and where its secrets are.
It is the one Fleet of its namespace. `paused: true` stops the controller from acting on the
fleet.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Fleet
metadata: {name: site-a, namespace: fleet-prod}
spec:
  images:
    k8s-metal: {source: {oci: registry.site.local/chalkos/k8s-metal@sha256:4c…}}
  files:
    - machineConfigRef: {name: site}
  secrets:
    secretRef: {name: site-a-secrets}
  rotationPolicy: {auto: true}
  paused: false
```

Without `secrets`, the controller keeps the secrets in a Secret it creates, named
`<fleet>-secrets`. [The secrets store](nodes.md#the-secrets-store) describes both. The Fleet's
`SecretsReady` condition tells whether the store holds every cluster and the materials their
images declare. The controller pins each image's tag to a digest in `status.images`;
[Pinned images](runs.md#pinned-images) describes how a moved tag is picked up.

## Cluster

A Cluster holds what all of its nodes share. Its nodes are the Machines of the MachinePools that name
it. `status.members` lists them, whichever pool they come from.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: prod, namespace: fleet-prod}
spec:
  flavor: kubernetes
  dependsOn: [{name: edge}]
  files:
    - machineConfigRef: {name: prod-cluster}
  rollout: {maxUnavailable: 1, trial: 10m}
  paused: false
```

`status.run` records the cluster's last run, and the `Progressing` condition says whether a run
goes on and why. [How the controller runs changes on a cluster](runs.md) describes when the
controller starts a run and what `paused` does to one.

## MachinePool

A MachinePool holds what part of a cluster shares: the image, documents, run defaults and a
`nodeTemplate`. The template's documents are rendered once per machine. Each `${…}` is a CEL
expression over `machine`, the Machine object. `machines` lists static members inline. The controller creates one Machine per entry, owned by the
pool, and keeps it in line with the entry. A change to such a machine goes into the pool's
entry: the controller undoes an edit of the Machine's spec.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: prod-workers, namespace: fleet-prod}
spec:
  clusterRef: {name: prod}
  imageName: k8s-metal
  files:
    - machineConfigRef: {name: prod-workers}
  rollout: {maxUnavailable: 2}
  nodeTemplate:
    - apiVersion: storage.chalkos.dev/v1alpha1
      kind: SystemDisk
      metadata: {name: system}
      spec: {disk: {path: "${machine.spec.facts.rootDisk}"}}
  machines:
    node1: {address: 192.168.1.11, facts: {rootDisk: /dev/nvme0n1}}
    node2: {address: 192.168.1.12, facts: {rootDisk: /dev/sda}}
```

Every template document needs `apiVersion`, `kind` and `metadata`. The API server checks nothing
else in it and keeps every field as written, so names and values may hold `${…}` expressions.
Machine names follow the same rules as node names: lower-case letters, digits, `-` and `.`.

## Machine

A Machine is one node. Its name is the node's name, which install writes into the node's
certificate, so a Machine is never renamed. `facts` holds free-form values that the pool's
`nodeTemplate` reads. `fingerprint` pins the certificate the node presents in maintenance mode;
[Trusting the node](nodes.md#trusting-the-node) describes it. The controller writes `status`. A Machine is written by hand, or created by
the controller from an entry of its pool's `machines`; the pool owns such a Machine.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Machine
metadata: {name: prod-workers-7xk2p, namespace: fleet-prod}
spec:
  poolRef: {name: prod-workers}
  address: 10.244.3.17
  facts: {rootDisk: /dev/vda, rack: r12}
  locked: false
status:
  phase: Running
  observedGeneration: 1
  os:
    fingerprint: 9f86d081…
    rootHash: "3b…"
    stagedRootHash: "3b…"
    certificateNotAfter: "2027-12-07T10:00:00Z"
    trustGeneration: 7
  config: {running: "sha256:c2…", desired: "sha256:c2…"}
  conditions:
    - {type: UpToDate, status: "True", reason: UpToDate, lastTransitionTime: "2026-12-07T10:00:00Z"}
```

`phase` is one of `Pending`, `Maintenance`, `Installing`, `Running`, `Updating`, `Removing`,
`Unreachable` and `Failed`. The config versions are hashes of the node's documents, with each secret value replaced by
its hash. When `desired` equals `running`, the node runs its desired config. `status.update` says
where the node stands in its cluster's last run, and the phase is `Updating` while a run changes
it; [Where is a run recorded?](runs.md#where-is-a-run-recorded) describes both. `locked: true`
keeps the controller's runs from changing the node.
[What the controller reads from installed nodes](nodes.md#what-the-controller-reads-from-installed-nodes)
lists every status field and condition the controller writes.

```text
$ kubectl get cmach -n fleet-prod
NAME                 POOL           ADDRESS       PHASE     UP-TO-DATE   AGE
prod-workers-7xk2p   prod-workers   10.244.3.17   Running   True         3d
```

## MachineConfig

A MachineConfig holds config documents as multi-document YAML, the same text chalkctl reads from a
file. A Fleet, Cluster, MachinePool or Machine names it in `files`. Secret values never go in a
MachineConfig: Secret documents name their sources, such as `kubernetes://<secret>/<key>` for a
key of a Kubernetes Secret in the same namespace. [How the controller reads a
fleet](fleet.md#members-and-desired-config-versions) says how the controller resolves them.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: prod-cluster, namespace: fleet-prod}
spec:
  documents: |
    apiVersion: chalkos.dev/v1alpha1
    kind: Endpoint
    metadata: {name: issuers}
    spec: {addresses: [10.0.0.11, 10.0.0.12, 10.0.0.13]}
```
