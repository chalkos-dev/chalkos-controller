---
title: "Provisioning machines and load balancers"
description: "How the chalkos controller makes the infrastructure of a cluster from ProvisionClasses and Provisions, and the example classes kubevirt-node and service-lb"
---

# Provisioning machines and load balancers

A Provision asks the controller for infrastructure: virtual machines that join a MachinePool, or a
load balancer in front of a cluster's API. A ProvisionClass says how that infrastructure is made.
The controller renders the class's resource graph for each Provision, applies the objects it
renders, and keeps them in step with the Provision's members. The graph also emits the Machines
and Endpoints that stand for what it made, and the controller installs and runs those as it does
hand-written ones.

The controller comes with no classes. A platform admin writes them, or copies and adapts the two
example classes in
[`examples/classes`](https://github.com/chalkos-dev/chalkos-controller/tree/main/examples/classes)
of the repository:

- `kubevirt-node` makes a KubeVirt virtual machine per member, booted from a chalkos KVM image, and
  the Machine of each.
- `service-lb` makes a Service of type LoadBalancer in front of a pool, and the Endpoint of the
  cluster's config with the address the load balancer got.

[Kinds](kinds.md) lists the fields and conditions of ProvisionClass, Provision and Endpoint.

## What a class is

A ProvisionClass is cluster-scoped, and a platform admin writes it. It has three parts:

- `schema`: the values a Provision may set, in KRO's SimpleSchema, such as
  `cpu: "integer | default=2 minimum=1"`. A field is a type followed by its markers: `default`,
  `required`, `minimum`, `maximum` and the others SimpleSchema knows.
- `types`: custom types that `schema` names, such as a port with a name and a number.
- `resources`: the graph. Each resource has an `id` and either a `template`, an object the class
  makes, or an `externalRef`, objects it reads. `forEach`, `includeWhen` and `readyWhen` work as in
  KRO.

The controller evaluates the graph with KRO's engine, linked into the controller, so a management
cluster needs no KRO installation. Templates hold `${…}` CEL expressions. They read the Provision
under `schema`: its name under `schema.metadata.name`, its values with the class's defaults under
`schema.spec`, and what the controller passes down under `schema.spec.chalkos`:

| Field | Holds |
|---|---|
| `schema.spec.chalkos.cluster` | the Provision's Cluster: the one its pool names, or its `clusterRef` |
| `schema.spec.chalkos.pool` | the Provision's MachinePool; empty for a Provision of a cluster |
| `schema.spec.chalkos.members` | the members to render, each `{name: …}`; members being removed are left out |

The key `chalkos` of `schema` and type names starting with `chalkos` are reserved.

The controller compiles each class against the API server's discovery and holds it to these
rules. A class whose graph compiles and keeps them is `Ready=True` with reason `Compiled` and the
message "the graph compiles". A class that breaks one is `Ready=False` with reason
`CompileFailed`, and the condition's message names the rule:

- Every object is namespaced and lives in the Provision's namespace, so a template names no
  namespace, and an `externalRef` reads in the Provision's namespace alone.
- Each resource has a fixed `apiVersion` and `kind`.
- A resource that makes Machines iterates `${schema.spec.chalkos.members}` with one `forEach`
  variable and names each Machine after its member, `${m.name}`. The controller picks the member
  names, so it knows which Machine belongs to which member.

`omit()` leaves a field out of an object. A class uses it for optional fields, such as a
StorageClass that falls back to the cluster's default when the value is empty:

```yaml
storageClassName: "${schema.spec.storageClass != '' ? schema.spec.storageClass : omit()}"
```

The controller applies each object with server-side apply, as field manager
`fleet.chalkos.dev/provision/<provision>`, and labels it `fleet.chalkos.dev/provision=<provision>`.
Machines and Endpoints also get the label `fleet.chalkos.dev/cluster=<cluster>`. An object whose
resource is pending, because a value it reads is not there yet, stays as it is.

## How to apply the example classes

The example classes are a kustomization in `examples/classes` of the repository. A checkout
applies them as they are:

```console
$ kubectl apply -k examples/classes
clusterrole.rbac.authorization.k8s.io/chalkos-controller-class-kubevirt-node created
clusterrole.rbac.authorization.k8s.io/chalkos-controller-class-service-lb created
provisionclass.fleet.chalkos.dev/kubevirt-node created
provisionclass.fleet.chalkos.dev/service-lb created
$ kubectl get provisionclasses
NAME            READY   PERMITTED   OUTPUTS        AGE
kubevirt-node   True    True        ["Machine"]    12s
service-lb      True    True        ["Endpoint"]   12s
```

`OUTPUTS` lists the kinds of `fleet.chalkos.dev` the class makes. Without a checkout, kubectl
reads the kustomization from GitHub at a release's tag; pin the tag of the controller you run:

```console
$ kubectl apply -k 'https://github.com/chalkos-dev/chalkos-controller//examples/classes?ref=v0.3.2' # x-release-please-version
```

To adapt a class, copy its file, change it, and apply the copy with `kubectl apply -f`. A class
under a new name needs a new ClusterRole name too, so that the copy does not replace the
example's role.

Each example class comes with a ClusterRole labelled
`fleet.chalkos.dev/aggregate-to-controller: "true"` that grants the controller the class's kinds
other than its own, such as KubeVirt's VMs and Services. A class you write needs such a role as
well; [How to write a class](#how-to-write-a-class) describes these roles.

A class applied before the API server serves its kinds, such as `kubevirt-node` before KubeVirt
is installed, is `Ready=False` with reason `KindNotServed`. The controller compiles it again every
`--retry-interval`, so the class turns `Ready` once KubeVirt's CRDs are installed:

```console
$ kubectl get provisionclass kubevirt-node -o jsonpath='{.status.conditions[?(@.type=="Ready")].reason}'
KindNotServed
```

## kubevirt-node

`kubevirt-node` makes, for each member, a KubeVirt VirtualMachine and a Machine of the same name.
It reads the VM's virt-launcher pod to find the Machine's address.

| Value | Default | Meaning |
|---|---|---|
| `bootDisk` | required | the image's containerDisk, `docker://<registry>/<repository>@sha256:<digest>` |
| `cpu` | `2` | virtual CPU cores |
| `memory` | `4Gi` | guest memory |
| `diskSize` | `20Gi` | the root disk's gross size |
| `storageClass` | `""` | the root disk's StorageClass; empty takes the cluster's default |
| `secureBoot` | `false` | UEFI Secure Boot, with SMM |

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Provision
metadata: {name: prod-workers, namespace: fleet-site}
spec:
  classRef: {name: kubevirt-node}
  poolRef: {name: workers}
  replicas: 2
  values:
    memory: 8Gi
    bootDisk: "docker://ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-kvm-disk@sha256:b64e274012af43e1a6b646531537c9237243a9a5328f4a95383d6e178c77a34e"
```

### How the VM boots

A chalkos release publishes each KVM image twice: as the image a Cluster's `images` names, such
as `k8s-1-37-kvm`, and as a containerDisk with `-disk` appended, such as `k8s-1-37-kvm-disk`. CDI
imports the containerDisk into the VM's root disk, a DataVolume named `<member>-root`. `bootDisk`
names it by its digest alone, because CDI's registry source takes no tag next to a digest.

`diskSize` is the disk's gross size. It holds the image's system region, about 7.4 GiB at
chalkos's defaults, and the VAR partition the pool's SystemDisk document asks for. The default
20Gi gives the guest 19.6 GiB, so a pool's SystemDisk with `var: {size: 8G}` fits.

The image boots in maintenance mode, and its chalkd answers on the VM's address. The controller
installs the node in place on the same disk, so the VM has a single disk. The pool's
`nodeTemplate` names that disk through the fact the class sets on each Machine,
`rootDisk: /dev/vda`:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: workers, namespace: fleet-site}
spec:
  clusterRef: {name: prod}
  imageName: k8s
  nodeTemplate:
    - apiVersion: storage.chalkos.dev/v1alpha1
      kind: SystemDisk
      metadata: {name: system}
      spec:
        disk: {path: "${machine.spec.facts.rootDisk}"}
        var: {size: 8G}
```

Published chalkos images carry no Bootstrap CA, so the controller trusts the first certificate a
node presents and records its fingerprint (trust on first use).

### Firmware, Secure Boot and the TPM

The VM boots with UEFI, and keeps its EFI variables and its TPM in PVCs. A node seals its STATE
partition to the TPM, so a TPM whose state does not outlive the virt-launcher pod loses the key
when the pod restarts. KubeVirt keeps that state in PVCs of the StorageClass that the KubeVirt CR
names in `vmStateStorageClass`; without it, KubeVirt refuses persistent TPMs.

Secure Boot is off by default. KubeVirt's Secure Boot firmware has Microsoft's keys enrolled, and
published chalkos images are signed with no key that firmware trusts, so they would not boot with
it. `secureBoot: true` turns on Secure Boot and the SMM it needs, for images signed with keys the
firmware trusts.

### Addresses and the bridge binding

The VM joins the pod network with KubeVirt's bridge binding, so the VM's interface carries the
virt-launcher pod's IP. That one address is the Kubernetes node IP inside the VM, the Machine's
address and the backend address of a Service in front of the pool. The masquerade binding would
give every VM the same address, 10.0.2.2, behind NAT, so kubelet would register a wrong node IP.

The class labels the VM's pod with `fleet.chalkos.dev/cluster`, `fleet.chalkos.dev/pool` and
`fleet.chalkos.dev/machine`, and reads the running pod of each member through an `externalRef`.
A Machine's address is its pod's `status.podIP`; until the pod runs, the Machine's resource is
pending and the Machine waits.

```console
$ kubectl -n fleet-site get pods -l kubevirt.io=virt-launcher -L fleet.chalkos.dev/machine
NAME                                   READY   STATUS    RESTARTS   AGE   MACHINE
virt-launcher-prod-workers-7xk2p-q8d   3/3     Running   0          4m    prod-workers-7xk2p
$ kubectl -n fleet-site get cmach prod-workers-7xk2p -o jsonpath='{.spec.address}'
10.244.1.17
```

A restarted VM gets a new pod and so a new address, and the class updates its Machine.

KubeVirt and the cluster's network must allow the bridge binding:

- The KubeVirt CR sets `permitBridgeInterfaceOnPodNetwork: true`.
- The CNI answers ARP for pod IPs on the same node. The VM's guest asks for its neighbours' MAC
  addresses on the pod network, and a CNI that routes pod traffic without answering ARP, such as
  kind's kindnet, leaves those requests unanswered. On kind, setting
  `net.ipv4.conf.default.proxy_arp=1` on the nodes before KubeVirt starts makes the host answer.

```yaml
apiVersion: kubevirt.io/v1
kind: KubeVirt
metadata: {name: kubevirt, namespace: kubevirt}
spec:
  configuration:
    vmStateStorageClass: standard
    network:
      permitBridgeInterfaceOnPodNetwork: true
```

## service-lb

`service-lb` makes a Service of type LoadBalancer, named after the Provision, whose backends are
the virt-launcher pods of one pool, and an Endpoint of the cluster's config with the address the
load balancer got. A Provision of `service-lb` names its Cluster with `clusterRef`, because it
makes no Machines.

| Value | Default | Meaning |
|---|---|---|
| `endpoint` | required | the Endpoint document's name, which the cluster's config names in `endpointRef` fields |
| `pool` | required | the MachinePool whose machines are the backends |
| `ports` | required | the ports, each `{name, port}`; the Service forwards each to the same port |
| `loadBalancerIP` | `""` | the address to ask for; empty lets the load balancer choose |

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Provision
metadata: {name: prod-api, namespace: fleet-site}
spec:
  classRef: {name: service-lb}
  clusterRef: {name: prod}
  values:
    endpoint: api
    pool: control-plane
    ports: [{name: apiserver, port: 6443}]
```

The cluster's config then reaches its API through the Endpoint, as a Kubernetes Cluster document
does with `endpoint: {endpointRef: {name: api, port: apiserver}}`:

```console
$ kubectl -n fleet-site get cep
NAME       CLUSTER   ENDPOINT   ADDRESSES           AGE
prod-api   prod      api        ["172.18.255.10"]   2m
```

The Endpoint exists once the load balancer has an address, before any backend runs. Until then
the Provision's `Ready` condition is `False` with reason `Pending` and the message
`waiting for endpoint`, the id of the resource that waits. A node's config that names the
Endpoint does not build without it, so the first control plane node waits for the address, and
its API server certificate carries it. The Service publishes no pod that is
not ready, so traffic goes to the control plane nodes whose pods are ready.

## Provisions

A Provision names its class in `classRef`, and either a MachinePool in `poolRef` or a Cluster in
`clusterRef`. `values` are the class's values; the class's defaults fill in the rest, and a value
the class's schema lacks is refused. `classRef`, `poolRef` and `clusterRef` are immutable.

```console
$ kubectl -n fleet-site get provisions
NAME                 CLASS           POOL            REPLICAS   RUNNING   READY   AGE
prod-api             service-lb                                           True    6m
prod-control-plane   kubevirt-node   control-plane   1          1         True    6m
prod-workers         kubevirt-node   workers         2          2         True    6m
```

`-o wide` adds the `CLUSTER` column, which a Provision of a cluster fills. `READY` is the `Ready`
condition. Its reason says where a Provision is: `ClassNotReady`, `NoPool`, `ValuesInvalid`,
`GraphFailed`, `Conflict`, `Pending`, `Removing`, `Joining` and, once every object is applied and
every member runs, `Provisioned`. [Kinds](kinds.md) describes each. While members join, the
message counts them:

```console
$ kubectl -n fleet-site get provision prod-workers -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
1 of 2 members run
```

### Members and scaling

A Provision of a pool keeps `replicas` members. Each member has a name `<provision>-<5 random
characters>`, which its Machine and, in `kubevirt-node`, its VM take. A name is never used twice.
`status.members` lists the members, oldest first, with their states: `Pending` until the Machine
exists, `Joining` until it runs, `Running`, and `Removing` once it leaves.

```console
$ kubectl -n fleet-site scale provision prod-workers --replicas 3
provision.fleet.chalkos.dev/prod-workers scaled
```

Scaling down removes the newest members.

### Replacing a machine

The annotation `fleet.chalkos.dev/replace=true` on a Machine of a Provision replaces it: a new
member joins first, and the old one is removed once the new one runs.

```console
$ kubectl -n fleet-site annotate cmach prod-workers-7xk2p fleet.chalkos.dev/replace=true
machine.fleet.chalkos.dev/prod-workers-7xk2p annotated
```

A Provision's Machine deleted by hand is replaced too. Its member goes `Removing`, its other
objects are removed, and the replica count brings a new member. The Machine is not made again
under its old name.

### Removal order

A member that leaves, and every object of a deleted Provision, is removed in order. Machines go
first, because a Machine's finalizer runs its cluster's remove phase, which needs the machine's
VM. The other objects follow by their place in the graph, the objects that read others before the
objects they read. While objects are removed, the Provision's `Ready` reason is `Removing`. An
Endpoint stays while its Cluster exists and is not being deleted, because the Cluster's nodes'
config holds it, so deleting a `service-lb` Provision waits for its Cluster, and the `Removing`
message says so.

`paused: true` stops the controller from changing the Provision's members and objects.

## How to write a class

A class is YAML in the same shape as the example classes, which are a starting point. The
controller needs permission to make and read every kind a class names. Its ServiceAccount gets the rules of
every ClusterRole labelled `fleet.chalkos.dev/aggregate-to-controller=true`, so a platform admin
grants a class's kinds with such a role next to the class:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: chalkos-controller-class-metal-node
  labels:
    fleet.chalkos.dev/aggregate-to-controller: "true"
rules:
  - apiGroups: [metal3.io]
    resources: [baremetalhosts]
    verbs: [get, list, watch, create, update, patch, delete]
```

The controller checks with access reviews that it holds every verb it needs: `get`, `create`,
`patch`, `update` and `delete` on a template's resource, and `get` and `list` on an externalRef's.
With all of them, the class's `Permitted` condition is `True` with reason `Permitted` and the
message "the controller may make and read every object the class names". Until then it is `False`
with reason `NotPermitted`, and its message lists each missing verb as
`<verb> <group>/<resource>`, with `core` for the core group:

```console
$ kubectl get provisionclass metal-node
NAME         READY   PERMITTED   OUTPUTS       AGE
metal-node   True    False       ["Machine"]   30s
$ kubectl get provisionclass metal-node -o jsonpath='{.status.conditions[?(@.type=="Permitted")].message}'
missing: get metal3.io/baremetalhosts, create metal3.io/baremetalhosts, patch metal3.io/baremetalhosts, update metal3.io/baremetalhosts, delete metal3.io/baremetalhosts (grant them with a ClusterRole labelled fleet.chalkos.dev/aggregate-to-controller=true)
```

The controller checks a class that is not permitted again every `--retry-interval`, so the class
turns `Permitted` soon after the ClusterRole is applied. `Permitted` does not hold the class's
Provisions back: until then, the API server refuses what the controller may not make, and those
Provisions report `GraphFailed`.

A class may be edited. The controller renders its Provisions again and applies the objects that
changed. KubeVirt marks a running VM whose spec changed as `RestartRequired` and does not restart
it, so a changed `kubevirt-node` takes effect on the VM's next restart.
