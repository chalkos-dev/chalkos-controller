---
title: "Kinds"
description: "The fleet.chalkos.dev/v1alpha1 kinds the chalkos controller serves: Cluster, MachinePool, Machine, MachineConfig, Operation, Endpoint, ProvisionClass and Provision, with examples"
---

# Kinds

The controller serves eight kinds in the API group `fleet.chalkos.dev`, version `v1alpha1`. All but
ProvisionClass are namespaced. Cluster, MachinePool and Machine have the same fields as the cluster documents that
chalkctl reads, so a cluster means the same in both tools. The controller adds a few fields of its
own, such as `paused`. Operation is the controller's own: a one-off request on a cluster, such as a
rotation, that chalkctl makes with a command. ProvisionClass and Provision are the controller's too:
they make the infrastructure of machines and load balancers, described under
[Provisions](#provisions).

Three things differ, because the controller reads nothing from local files:

- `files` takes `{machineConfigRef: {name: …}}` entries, each naming a MachineConfig in the same
  namespace, where chalkctl takes file paths.
- An image source is `oci` alone; chalkctl also takes an image build's `directory`.
- `secrets` is `secretRef` alone; chalkctl also takes a secrets `file`.

A namespace holds any number of Clusters. Each MachinePool and each Machine names its Cluster in
`clusterRef`, and the controller manages each Cluster on its own.

The controller creates the Machines of a pool's inline machines, and writes each cluster's members
and each machine's desired config version; [How the controller builds a cluster](clusters.md)
describes how. It keeps each cluster's secrets in a Kubernetes Secret, which
[How the controller keeps secrets and reaches nodes](nodes.md) describes along with what it reads
from installed nodes. The CRDs are in `config/crd/`. The controller's ClusterRole is in
`config/rbac/`, next to the aggregated ClusterRole that grants what ProvisionClasses make.
`config/policy/` holds a ValidatingAdmissionPolicy that lets a user create an Operation only of a
kind RBAC grants them as the subresource `operations/core.<kind>` or
`operations/<flavor>.<operation>`, which [Who may run what](operations.md#who-may-run-what)
describes. A release's `install.yaml` installs them with the controller, and
[Install the controller](install.md) describes it. The [API reference](reference/api.md)
lists every field of each kind.

| Kind | Holds | Status |
|---|---|---|
| Cluster | the flavor, the image catalogue, the documents its nodes get, where its secrets are, run defaults | members, pinned images, trust, last run, conditions |
| MachinePool | the image and documents of part of a cluster, a per-node template, inline machines | conditions |
| Machine | one node: its cluster, pool, address, facts and own documents | phase, OS, config versions, place in a run, conditions |
| MachineConfig | config documents as multi-document YAML | none |
| Operation | one request on one cluster: a rotation, a change of the revocation lists, a removal, a renewal or a flavor operation | phase, what it did, conditions |
| Endpoint | an address of a cluster, such as its load balancer's, which its nodes get as an Endpoint document | none |
| ProvisionClass | the values a Provision may set and the resource graph that makes its objects; cluster-scoped | whether the graph compiles, whether the controller may make its objects, the kinds it makes |
| Provision | a class, a pool or cluster, replicas and values | members, the objects it made, pending resources, conditions |

`kubectl get chalkos` lists the objects of every kind. `cmach` is the short name of Machine, `cop`
of Operation and `cep` of Endpoint.

Cluster API also has kinds named Cluster, Machine and MachinePool. On a management cluster that
runs both, `kubectl get machines` may pick either group, so name the group in full, as in
`kubectl get machines.fleet.chalkos.dev`, or use `kubectl get chalkos` or `cmach`.

## Cluster

A Cluster holds what all of its nodes share: the flavor its images carry, the images its pools
name, the documents every node gets, where its secrets are and its run defaults. Its nodes are the
Machines of the MachinePools that name it. `status.members` lists them, whichever pool they come
from. `paused: true` stops the controller from acting on the cluster.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: prod, namespace: fleet-prod}
spec:
  flavor: kubernetes
  images:
    k8s-metal: {source: {oci: registry.site.local/chalkos/k8s-metal@sha256:4c…}}
  files:
    - machineConfigRef: {name: prod-cluster}
  secrets:
    secretRef: {name: prod-secrets}
  rollout: {maxUnavailable: 1, trial: 10m}
  rotationPolicy: {auto: true}
  paused: false
```

Without `secrets`, the controller keeps the cluster's secrets in a Secret it creates, named
`<cluster>-secrets`. [The secrets store](nodes.md#the-secrets-store) describes both. The
`SecretsReady` condition tells whether the store holds the materials the cluster's images declare,
and `status.trust` shows the trust the store records:
[The trust status](nodes.md#the-trust-status) lists its fields. The controller pins each image's
tag to a digest in `status.images`; [Pinned images](runs.md#pinned-images) describes how a moved
tag is picked up.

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
certificate, so a Machine is never renamed. `clusterRef` names its cluster, the same one its
pool's `clusterRef` names, and never changes. `facts` holds free-form values that the pool's
`nodeTemplate` reads. `fingerprint` pins the certificate the node presents in maintenance mode;
[Trusting the node](nodes.md#trusting-the-node) describes it. The controller writes `status`. A Machine is written by hand, or created by
the controller from an entry of its pool's `machines`; the pool owns such a Machine.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Machine
metadata: {name: prod-workers-7xk2p, namespace: fleet-prod}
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
[What the controller reads from installed nodes](nodes.md#what-the-controller-reads-from-installed-nodes)
lists every status field and condition the controller writes. `status.os.certificateRenewAt` is
from when the node's certificate is due for renewal, two thirds into its lifetime;
[Node certificates](operations.md#node-certificates) describes how the controller renews it.

Once its node is installed, a Machine carries the finalizer `fleet.chalkos.dev/remove`. Deleting
it runs the remove phase of the cluster's flavor about the node and retires its name before the
Machine goes, with the phase `Removing` meanwhile;
[Removing a node](operations.md#removing-a-node) describes it.

```text
$ kubectl get cmach -n fleet-prod
NAME                 CLUSTER   POOL           ADDRESS       PHASE     UP-TO-DATE   AGE
prod-workers-7xk2p   prod      prod-workers   10.244.3.17   Running   True         3d
```

## MachineConfig

A MachineConfig holds config documents as multi-document YAML, the same text chalkctl reads from a
file. A Cluster, MachinePool or Machine names it in `files`. Secret values never go in a
MachineConfig: Secret documents name their sources, such as `kubernetes://<secret>/<key>` for a
key of a Kubernetes Secret in the same namespace. [How the controller builds a
cluster](clusters.md#members-and-desired-config-versions) says how the controller resolves them.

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

## Operation

An Operation asks for one change on one cluster that no drift starts: a rotation, a change of the
revocation lists, a node's removal, a renewal of node certificates, or an operation of the
cluster's flavor. `clusterRef` names the cluster, and exactly one of `rotate`, `revoke`,
`unrevoke`, `pruneRevoked`, `remove`, `renew` and `run` says what to do. Neither changes once the
Operation is created, apart from a rotation's `finishNow`, which can be set and then stays set.
The controller writes `status`.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: prod-cas-2026-12, namespace: fleet-prod}
spec:
  clusterRef: {name: prod}
  rotate: {target: cas}
status:
  operation: rotate prod/cas
  phase: Paused
  executor: controller/chalkos-controller-6d9f7-x2kq8/prod-cas-2026-12
  fence: prod/61
  rotation:
    target: prod/cas
    begun: "2026-12-09T10:14:02Z"
    phase: refresh
    applied: true
    asked: "2026-12-09T10:31:40Z"
    guards:
      - kind: Outputs
        name: outputs
        overridable: true
        outputs: [Operation fleet-prod/alice-kubeconfig]
        reason: 1 output derived from ca was issued by the old value, which the finish stops trusting
  conditions:
    - {type: Progressing, status: "False", reason: Guard, message: "the finish waits for 1 guard: outputs; set spec.rotate.finishNow to finish now"}
```

`phase` is one of `Pending`, `Running`, `Paused`, `Succeeded` and `Failed`, and the `Progressing`
condition says why. Per kind, the status records what the Operation did: `rotation` with the
guards its finish waits at, `revocation` with a revoke's cutoff and the trust generations,
`renewed`, or a flavor operation's `outputs`. A flavor operation whose outputs derive from the
cluster's materials also records `materials`, the versions of those materials its outputs were
made from, and has a `Stale` condition that turns `True` once a rotation changes them; the
controller then runs it again.

```text
$ kubectl get cop -n fleet-prod
NAME               CLUSTER   OPERATION                    PHASE       STALE   AGE
alice-kubeconfig   prod      run k8s/kubeconfig on prod   Succeeded   True    19d
prod-cas-2026-12   prod      rotate prod/cas              Paused              17m
```

[Operations](operations.md) describes each kind, its status and how Operations share a cluster with
its runs.

## Provisions

A ProvisionClass describes how something is provisioned, and a Provision asks a class for it. A
platform admin writes the class: the values a Provision may set, with defaults, and a resource graph
in [KRO](https://kro.run)'s format of templates and externalRefs. The controller renders the graph
for each Provision and applies the objects it makes in the Provision's namespace. Among them are
Machines, which join the Provision's pool, and Endpoints, which carry a load balancer's address to
its cluster. The controller comes with no classes; `kubevirt-node` and `service-lb` below are the
example classes that [Provisioning](provisioning.md#how-to-apply-the-example-classes) describes.

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Provision
metadata: {name: prod-workers, namespace: fleet-prod}
spec:
  classRef: {name: kubevirt-node}
  poolRef: {name: workers}
  replicas: 2
  values: {cpu: 4, memory: 8Gi}
```

A Provision names exactly one of `poolRef` and `clusterRef`. With `poolRef`, it needs `replicas` and
keeps that many members, and `kubectl scale` changes the count. With `clusterRef`, it has no
`replicas` and makes objects of a cluster that are no machines, such as a load balancer and its
Endpoint. `paused: true` stops the controller from changing the Provision's members and objects.

### Class conditions

The controller compiles each class against the API server's discovery, so a class's resources
must be kinds the API server serves. It then checks, with access reviews, that it may make and read
every object the class names. Two conditions report the result:

- `Ready` is `True` with reason `Compiled` once the graph compiles and keeps the controller's rules.
  The reason `KindNotServed` means that the API server does not serve a kind the class names yet,
  as before its CRD is installed; the controller compiles the class again every
  `--retry-interval`. Any other compile error has the reason `CompileFailed`.
- `Permitted` is `True` once the controller holds every verb it needs: get, create, patch, update
  and delete on a template's resource, get and list on an externalRef's. Otherwise its reason is
  `NotPermitted`, and its message lists the missing verbs, as `missing: get core/pods, list core/pods
  (grant them with a ClusterRole labelled fleet.chalkos.dev/aggregate-to-controller=true)`.

The controller's ServiceAccount is bound to the ClusterRole `chalkos-controller-provision`, which
aggregates the rules of every ClusterRole labelled `fleet.chalkos.dev/aggregate-to-controller: "true"`.
Granting a class's kinds therefore takes one such ClusterRole, and the class turns `Permitted` on
its next check.

```text
$ kubectl get provisionclasses
NAME            READY   PERMITTED   OUTPUTS        AGE
kubevirt-node   True    True        ["Machine"]    3d
service-lb      True    True        ["Endpoint"]   3d
```

### Members

A member is a machine name that a Provision of a pool renders, `<provision>-<5 random characters>`.
The controller records a new member in `status.members` before it makes anything of it, and never
reuses a name. A member's state follows its Machine: `Pending` until the Machine exists, `Joining`
until it runs, then `Running`. A member that leaves the graph is `Removing`: its Machine is deleted
first, so the cluster's remove phase runs while the machine's infrastructure is still there, then
its other objects. Scaling in removes the newest members.

Setting the annotation `fleet.chalkos.dev/replace: "true"` on a Provision's Machine replaces the
machine: a new member joins, and the old one is removed once the new one runs. A Provision's Machine
deleted by hand is replaced as well: its member goes `Removing`, and the replica count brings a new
one.

### Provision conditions

`Ready` says where a Provision is. While it is not `True`, the controller evaluates the Provision
every 10 seconds, because it watches none of the objects a class makes; once it is `True`, every
`--provision-resync`. The reasons:

| Reason | Meaning |
|---|---|
| `ClassNotReady` | the class is missing, or its `Ready` condition is not `True` |
| `NoPool` | the MachinePool of `poolRef` does not exist |
| `ValuesInvalid` | `values` do not keep the class's schema |
| `GraphFailed` | the graph could not be rendered, or an object not be applied or removed |
| `Conflict` | an object of a name the graph renders exists, and the Provision did not make it |
| `Pending` | resources wait for data, such as a load balancer's address, or for their `readyWhen` |
| `Removing` | objects that left the graph, or of a deleted Provision, are being removed |
| `Joining` | members' Machines do not run yet |
| `Provisioned` | every object of the graph is applied, and every member runs |

`status.inventory` lists the objects the Provision made, and `status.pending` the resources that
wait. A pending resource's objects stay as they are, so a value that is briefly missing removes
nothing. A deleted Provision is held by its finalizer until the controller has removed every object
of its inventory. An Endpoint stays while its Cluster exists and is not being deleted, since its
nodes' config holds it, and the `Removing` message says so.

```text
$ kubectl get provisions,cep -n fleet-prod
NAME                                         CLASS           POOL      REPLICAS   RUNNING   READY   AGE
provision.fleet.chalkos.dev/prod-api         service-lb                                     True    3d
provision.fleet.chalkos.dev/prod-workers     kubevirt-node   workers   2          1         False   3d

NAME                                   CLUSTER   ENDPOINT   ADDRESSES           AGE
endpoint.fleet.chalkos.dev/prod-api    prod      api        ["172.18.255.10"]   3d
```
