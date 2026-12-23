---
title: "Kinds"
description: "The fleet.chalkos.dev/v1alpha1 kinds the chalkos controller serves: Cluster, MachinePool, Machine, MachineConfig, Operation, Endpoint, ProvisionClass and Provision, with examples"
---

# Kinds

The controller serves eight kinds in the API group `fleet.chalkos.dev`, version `v1alpha1`. All but
ProvisionClass are namespaced. Cluster, MachinePool and Machine have the same fields as the cluster
documents that chalkctl reads, so a cluster means the same in both tools. The controller adds a few fields of its
own, such as `paused`. Operation is the controller's own: a one-off request on a cluster, such as a
rotation, for which chalkctl has a command. ProvisionClass and Provision are the controller's too:
they make the infrastructure of machines and load balancers.

The controller reads nothing from local files, so the API server refuses the fields that name
them. `chalkctl cluster import` turns a cluster that uses them into objects:

| Field | chalkctl | Controller |
|---|---|---|
| `configs: [{name: …}]` | MachineConfigs of the cluster files | MachineConfigs of the namespace |
| `files: [paths]` | config files, relative to the declaring file | refused |
| `images.*.source.directory` | an image build's directory | refused: name the image's `oci` reference |
| `secrets.file` | a secrets file | refused: name a Secret in `secretRef` |
| `bootstrapClients[].file` | a PEM file of a bootstrap client | refused: name a `kubernetes.io/tls` Secret in `secretRef` |

The API server's message names the field and what to do instead:

```text
$ kubectl apply -f pool.yaml
The MachinePool "prod-workers" is invalid: spec.files: Invalid value: files is resolved by chalkctl; use chalkctl cluster import
```

A namespace holds any number of Clusters. Each MachinePool and each Machine names its Cluster in
`clusterRef`, and the controller manages each Cluster on its own. The CRDs are in `config/crd/`,
and the [API reference](../reference/api.md) lists every field of each kind.

| Kind | Holds | Status |
|---|---|---|
| Cluster | the flavor, the image catalogue, the documents its nodes get, where its secrets are, run defaults | members, pinned images, trust, last run, conditions |
| MachinePool | the image and documents of part of a cluster, a per-node template, inline machines | conditions |
| Machine | one node: its cluster, pool, address, facts and own documents | phase, OS, config versions, place in a run, conditions |
| MachineConfig | a list of config documents | none |
| Operation | one request on one cluster: a rotation, a change of the revocation lists, a removal, a renewal or a flavor operation | phase, what it did, conditions |
| Endpoint | an address of a cluster, such as its load balancer's, which its nodes get as an Endpoint document | none |
| ProvisionClass | the values a Provision may set and the resource graph that makes its objects; cluster-scoped | whether the graph compiles, whether the controller may make its objects, the kinds it makes |
| Provision | a class, a pool or cluster, replicas and values | members, the objects it made, pending resources, conditions |

`kubectl get chalkos` lists the objects of every kind. `cmach` is the short name of Machine, `cop`
of Operation and `cep` of Endpoint.

[Clusters as objects](course/clusters-as-objects.md), the first chapter of the course, sets these
kinds beside chalkctl's cluster files in a figure to explore.

## Cluster

A Cluster holds what all of its nodes share: the flavor its images carry, the images its pools
name, the documents every node gets, where its secrets are and its run defaults. Its nodes are the
Machines of the MachinePools that name it. `status.members` lists them, whichever pool they come
from. `paused: true` stops the controller from acting on the cluster.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: prod, namespace: chalkos}
spec:
  flavor: k8s
  images:
    k8s-metal: {source: {oci: registry.site.local/chalkos/k8s-metal@sha256:4c…}}
  configs:
    - {name: prod-cluster}
  secrets:
    secretRef: {name: prod-secrets}
  rollout: {maxUnavailable: 1, trial: 10m}
  rotationPolicy: {auto: true}
  paused: false
```

Without `secrets`, the controller keeps the cluster's secrets in a Secret it creates, named
`<cluster>-secrets`. [The secrets store](clusters.md#the-secrets-store) describes both. The
`SecretsReady` condition tells whether the store holds the materials the cluster's images declare,
and `status.trust` shows the trust the store records:
[The trust status](clusters.md#the-trust-status) lists its fields. The controller pins each image's
tag to a digest in `status.images`; [Pinned images](pinned-images.md) describes how a moved
tag is picked up.

`status.run` records the cluster's last run, and the `Progressing` condition says whether a run
goes on and why. [Runs](runs.md) describes when the controller starts a run, and
[Pause](pause.md) what `paused` does.

## MachinePool

A MachinePool holds what part of a cluster shares: the image, documents, run defaults and a
`nodeTemplate`. The template's documents are rendered once per machine. Each `${…}` is a CEL
expression over `machine`, the Machine object. `machines` lists static members inline. The controller creates one Machine per entry, owned by the
pool, and keeps it in line with the entry. A change to such a machine goes into the pool's
entry: the controller undoes an edit of the Machine's spec.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: prod-workers, namespace: chalkos}
spec:
  clusterRef: {name: prod}
  imageName: k8s-metal
  configs:
    - {name: prod-workers}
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
certificate, so a Machine is never renamed. `clusterRef` names its cluster, the same one its
pool's `clusterRef` names, and never changes. `facts` holds free-form values that the pool's
`nodeTemplate` reads. `fingerprint` pins the certificate the node presents in maintenance mode;
[Trusting the node](machines.md#trusting-the-node) describes it. The controller writes `status`. A
Machine is written by hand, or created by
the controller from an entry of its pool's `machines`; the pool owns such a Machine.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Machine
metadata: {name: prod-workers-7xk2p, namespace: chalkos}
spec:
  clusterRef: {name: prod}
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
    certificateRenewAt: "2027-08-07T18:00:00Z"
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
[What the controller reads from installed nodes](machines.md#what-the-controller-reads-from-installed-nodes)
lists every status field the controller writes. `status.os.certificateRenewAt` is from when the
node's certificate is due for renewal, two thirds into its lifetime;
[Maintenance jobs](maintenance-jobs.md#node-certificates) describes how the controller renews it.

Once the controller sends its node an install, or reads its node as installed, a Machine carries
the finalizer `fleet.chalkos.dev/remove`. Deleting it runs the remove phase of the cluster's
flavor about the node and retires its name before the Machine goes, with the phase `Removing`
meanwhile; [Removing a node](operations.md#removing-a-node) describes it.

```text
$ kubectl get cmach -n chalkos
NAME                 CLUSTER   POOL           ADDRESS       PHASE     UP-TO-DATE   AGE
prod-workers-7xk2p   prod      prod-workers   10.244.3.17   Running   True         3d
```

## MachineConfig

A MachineConfig holds a list of config documents, the same documents chalkctl reads from a config
file. A Cluster, MachinePool or Machine names it in `configs`. A node gets the MachineConfigs of its
Cluster first, then its pool's, then its machine's, then the pool's `nodeTemplate`; a MachineConfig
named twice counts once, where it comes first. `documents` holds one document at least, and each
document needs `apiVersion`, `kind` and `metadata`; the API server keeps every other field as
written. Secret values never go in a MachineConfig: Secret documents name their sources, such as
`kubernetes://<secret>/<key>` for a key of a Kubernetes Secret in the same namespace.
[Secret values from Kubernetes Secrets](clusters.md#secret-values-from-kubernetes-secrets) says how
the controller resolves them.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: prod-cluster, namespace: chalkos}
spec:
  documents:
    - apiVersion: chalkos.dev/v1alpha1
      kind: Endpoint
      metadata: {name: issuers}
      spec: {addresses: [10.0.0.11, 10.0.0.12, 10.0.0.13]}
```

## Operation

An Operation asks for one change on one cluster that no drift starts: a rotation, a change of the
revocation lists, a node's removal, a renewal of node certificates, or an operation of the
cluster's flavor. `clusterRef` names the cluster, and exactly one of `rotate`, `revoke`,
`unrevoke`, `pruneRevoked`, `remove`, `renew`, `run` and `disrupt` says what to do. Neither changes
once the Operation is created, apart from a rotation's `finishNow`, which can be set and then stays
set. The controller writes `status`.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: prod-node-issuer-2026-12, namespace: chalkos}
spec:
  clusterRef: {name: prod}
  rotate: {target: node-issuer}
status:
  operation: rotate prod/node-issuer
  phase: Succeeded
  executor: controller/chalkos-controller-6d9f7-x2kq8/prod-node-issuer-2026-12
  fence: prod/61
  started: "2026-12-09T10:14:02Z"
  finished: "2026-12-09T10:16:31Z"
  conditions:
    - {type: Progressing, status: "False", reason: Succeeded, message: "rotation prod/node-issuer is finished: …"}
```

`phase` is one of `Pending`, `Running`, `Paused`, `Succeeded` and `Failed`, and the `Progressing`
condition says why. Per kind, the status records what the Operation did: `rotation` with the
guards its finish waits at, `revocation` with a revoke's cutoff and the trust generations,
`renewed`, or a flavor operation's `outputs`. A flavor operation whose outputs derive from the
cluster's materials also records `materials`, the versions of those materials its outputs were
made from, and has a `Stale` condition that turns `True` once a rotation changes them; the
controller then runs it again.

```text
$ kubectl get cop -n chalkos
NAME                       CLUSTER   OPERATION                    PHASE       STALE   AGE
alice-kubeconfig           prod      run k8s/kubeconfig on prod   Succeeded   True    19d
prod-node-issuer-2026-12   prod      rotate prod/node-issuer      Succeeded           17m
```

[Operations](operations.md) describes each kind, its status and how Operations share a cluster with
its runs.

## ProvisionClass, Provision and Endpoint

A ProvisionClass describes how something is provisioned, and a Provision asks a class for it. A
platform admin writes the class: the values a Provision may set and a resource graph in
[KRO](https://kro.run)'s format. The controller renders the graph for each Provision and applies
the objects it makes in the Provision's namespace. Among them are Machines, which join the
Provision's pool, and Endpoints, which carry an address, such as a load balancer's, to the
cluster's config.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Provision
metadata: {name: prod-workers, namespace: chalkos}
spec:
  classRef: {name: kubevirt-node}
  poolRef: {name: workers}
  replicas: 2
  values: {cpu: 4, memory: 8Gi}
```

[Provisioning](provisioning.md) describes classes, Provisions and their members, and the
[KubeVirt guide](../guides/kubevirt.md) the example classes `kubevirt-node` and `service-lb`.
