---
title: "KubeVirt"
description: "Run a chalkos-k8s cluster of KubeVirt virtual machines with chalkos-controller: install the controller and its example classes, apply a Cluster, pools and Provisions, then reach, scale and remove the cluster"
---

# KubeVirt

This guide runs a [chalkos-k8s](https://k8s.chalkos.dev/) cluster inside another Kubernetes
cluster, the management cluster. The controller makes one KubeVirt virtual machine per node, boots each from the published `k8s-1-37-kvm` image of chalkos-k8s v0.10.0, installs it and
brings the cluster up. A Service of type LoadBalancer in front of the control planes carries the
cluster's API. At the end you read the cluster's nodes through that load balancer, add and replace
a worker by editing Kubernetes objects, and remove everything again.

The manifests are those of the controller's end-to-end test, which runs this guide's steps on kind
with KubeVirt. The guide uses kind as the management cluster too. Plan about an hour: the VMs
import their disks, install and bring the cluster up within the 40 minutes the end-to-end test
allows for it.

## What you get

The management cluster holds the controller and every object of the chalkos cluster `prod`:

| Object | What it does |
| --- | --- |
| Cluster `prod` | The flavor `k8s`, the image its nodes run and the documents every node gets. |
| MachinePools `control-plane` and `workers` | Each pool's documents, such as a `Node` document of type `controlplane` or `worker`, and the system disk every machine of the pool gets. |
| Provision `prod-api` | A Service of type LoadBalancer in front of the control planes, and the Endpoint `api` that the cluster's `Cluster` document names. |
| Provisions `prod-control-plane` and `prod-workers` | One VirtualMachine and one Machine per member of each pool: one control plane and one worker. |

```mermaid
flowchart LR
    subgraph mgmt["management cluster (kind)"]
        ctrl["chalkos controller"]
        lb["Service prod-api<br/>type LoadBalancer"]
        cp["VM prod-control-plane-…"]
        w["VM prod-workers-…"]
    end
    you["kubectl on your machine"]
    ctrl -->|installs, brings up| cp
    ctrl -->|installs, joins| w
    you -->|6443| lb --> cp
```

The controller comes with no knowledge of KubeVirt. Two ProvisionClasses, `kubevirt-node` and
`service-lb`, say how a Provision becomes VMs and Services; the controller repository publishes
them as examples. [Provisioning](../concepts/provisioning.md) describes classes and Provisions in
general.

## What you need

The management cluster needs:

- KubeVirt and CDI, the Containerized Data Importer, which imports each VM's root disk from a
  container image;
- a LoadBalancer implementation that gives a Service an address your machine reaches;
- `/dev/kvm` on the nodes that run the VMs, so KubeVirt runs them with hardware virtualization;
- KubeVirt's passt binding, which
  [The network the VMs need](#the-network-the-vms-need) describes;
- a StorageClass for the VMs' root disks and for the PVCs that keep their TPM and EFI state.

The guide sets up kind as such a cluster, on an x86-64 Linux machine with:

- Docker, and read and write access to `/dev/kvm`;
- about 9 GiB of free memory: the control plane VM takes 3 GiB, the worker 2 GiB, a second worker
  another 2 GiB, and kind, KubeVirt and the controller the rest;
- free disk for two to three VM disks of 20 GiB each, which kind's local-path StorageClass keeps
  on the host's disk;
- kubectl, Helm,
  [kind](https://kind.sigs.k8s.io/) and
  [cloud-provider-kind](https://github.com/kubernetes-sigs/cloud-provider-kind);
- chalkctl of chalkos v0.27.0, the chalkos release chalkos-k8s v0.10.0 builds on.

The end-to-end test installs the same KubeVirt and CDI releases as this guide, and takes kind and
cloud-provider-kind from the nixpkgs that the chalkos flake pins. chalkctl comes from the chalkos
flake or from the release's assets:

```sh
nix shell github:chalkos-dev/chalkos/v0.27.0#chalkctl
# or
gh release download v0.27.0 -R chalkos-dev/chalkos -p chalkctl-linux-amd64
install -D -m 0755 chalkctl-linux-amd64 ~/.local/bin/chalkctl  # ~/.local/bin must be on PATH
```

kind and cloud-provider-kind install with Go:

```sh
go install sigs.k8s.io/kind@v0.33.0
go install sigs.k8s.io/cloud-provider-kind@v0.10.0
```

## The network the VMs need

### Why the VMs use the passt binding

The `kubevirt-node` class joins each VM to the pod network with KubeVirt's passt binding. passt
hands the VM its virt-launcher pod's IP by DHCP and carries the VM's traffic through the pod's own
sockets, so it works with any CNI. That one address is the Kubernetes node IP inside the VM, the
Machine's address and the backend address of the API's Service. KubeVirt ships passt as a core
binding behind the `PasstBinding` feature gate, which is in beta and on by default, so the KubeVirt
CR needs no setting for it.

passt forwards inbound connections on every port except the kernel's ephemeral ports, 32768 to
60999, and chalkd's port 50000 lies among them. The class therefore lists the ports to forward on
the VM's interface, and passt forwards those alone: chalkd's 50000, and the ports chalkos-k8s's
nodes reach each other on, 6443, 10250, 2379, 2380, 5000 and VXLAN's UDP port 8472. A cluster
that uses NodePorts, BGP or another flavor's ports needs a copy of the class that lists them.

passt carries TCP, UDP and ICMP alone. The cluster inside the VMs must connect its pods over UDP,
as chalkos-k8s's flannel does with VXLAN; IPIP, GRE and routed pod ranges do not get through. No
address other than the pod's own reaches the VM, so VIPs announced by ARP or BGP do not work
either. [Production networking](#production-networking) describes networks without these limits.

On a host with AppArmor and Ubuntu's or Debian's `passt` package installed, often through podman,
the package's profile for `/usr/bin/passt` also confines KubeVirt's passt and denies it the paths
KubeVirt gives it. Every VM then fails to start with `Couldn't open log file
/var/run/kubevirt/passt.log: Permission denied` in the virt-launcher log. Remove that profile, for
example with `echo -n passt | sudo tee /sys/kernel/security/apparmor/.remove`, or put it in complain
mode on the nodes that run VMs. Ubuntu also restricts unprivileged user namespaces, which passt
sandboxes itself in; allow them with `sysctl -w kernel.apparmor_restrict_unprivileged_userns=0`.
The e2e does both on its runners.

### Why kind's pod and service subnets move

The VMs run Kubernetes themselves, with the chalkos-k8s defaults: pods in `10.244.0.0/16` and
services in `10.96.0.0/12`. kind uses the same ranges by default. Each VM takes its address from
the management cluster's pod range, so the management cluster's ranges must stay clear of the
inner cluster's: an inner pod or service address that equals an outer one leaves the VM two routes
to it. The kind config below moves kind's ranges to `10.200.0.0/16` and `10.201.0.0/16`. On
another management cluster, either keep its ranges clear of the inner ones, or set `podCIDRs` and
`serviceCIDRs` in the inner `Cluster` document, which chalkos-k8s's
[Kinds](https://k8s.chalkos.dev/reference/kinds/) lists.

## Create the management cluster

Write the kind config. It mounts `/dev/kvm` into the node, so that KubeVirt never falls back to
emulation, and moves the pod and service ranges:

```yaml title="kind.yaml"
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  podSubnet: 10.200.0.0/16
  serviceSubnet: 10.201.0.0/16
nodes:
  - role: control-plane
    extraMounts:
      - hostPath: /dev/kvm
        containerPath: /dev/kvm
```

Create the cluster, and start cloud-provider-kind in a second terminal. It runs in the foreground
and gives each Service of type LoadBalancer an address on kind's Docker network, which the host
reaches:

```sh
kind create cluster --name chalkos --config kind.yaml --wait 3m
```

```sh
# in a second terminal; it needs access to the Docker socket
cloud-provider-kind
```

### Install KubeVirt and CDI

Apply the operators with server-side apply, because KubeVirt's CRD is too large for the
annotation of client-side apply:

```sh
kubectl apply --server-side \
  -f https://github.com/kubevirt/kubevirt/releases/download/v1.10.0/kubevirt-operator.yaml \
  -f https://github.com/kubevirt/containerized-data-importer/releases/download/v1.67.0/cdi-operator.yaml
kubectl wait --for condition=Established --timeout 1m \
  crd/kubevirts.kubevirt.io crd/cdis.cdi.kubevirt.io
```

The KubeVirt CR keeps the VMs' TPM and EFI state in PVCs of kind's `standard` StorageClass. A
node seals its STATE partition to its TPM, so the TPM's state must outlive the virt-launcher pod;
without `vmStateStorageClass`, KubeVirt refuses persistent TPMs. The CDI CR takes CDI's defaults,
with kind's `standard` class as the default StorageClass:

```yaml title="kubevirt.yaml"
apiVersion: kubevirt.io/v1
kind: KubeVirt
metadata:
  name: kubevirt
  namespace: kubevirt
spec:
  configuration:
    vmStateStorageClass: standard
  workloadUpdateStrategy: {}
---
apiVersion: cdi.kubevirt.io/v1beta1
kind: CDI
metadata:
  name: cdi
spec:
  config: {}
```

```sh
kubectl apply -f kubevirt.yaml
kubectl wait -n kubevirt kv/kubevirt --for condition=Available --timeout 15m
kubectl wait cdi/cdi --for condition=Available --timeout 10m
```

On a management cluster of your own, name a StorageClass of it in `vmStateStorageClass`.

## Install the controller

Install the controller's Helm chart into the namespace `chalkos-system`, and give the namespace
the restricted Pod Security Standard:

<!-- x-release-please-start-version -->
```console
$ helm install chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
    --version 0.6.0 --namespace chalkos-system --create-namespace
Pulled: ghcr.io/chalkos-dev/charts/chalkos-controller:0.6.0
Digest: sha256:<digest>
NAME: chalkos-controller
NAMESPACE: chalkos-system
STATUS: deployed
REVISION: 1
$ kubectl label namespace chalkos-system pod-security.kubernetes.io/enforce=restricted
namespace/chalkos-system labeled
$ kubectl -n chalkos-system rollout status deployment/chalkos-controller
deployment "chalkos-controller" successfully rolled out
```

The release's `install.yaml` installs the same objects and labels the namespace itself:

```sh
kubectl apply -f https://github.com/chalkos-dev/chalkos-controller/releases/download/v0.6.0/install.yaml
kubectl -n chalkos-system rollout status deployment/chalkos-controller
```
<!-- x-release-please-end -->

[Install](../get-started/install.md) lists what both create and how to verify the release's
signatures.

## Apply the example classes

A ProvisionClass says how the controller makes infrastructure: the values a Provision may set and
a graph of objects to create per Provision, evaluated with KRO's engine inside the controller. The
controller repository has two example classes:

- `kubevirt-node` makes a KubeVirt VirtualMachine and a Machine per member of a pool. CDI imports
  the image's containerDisk into the VM's root disk, and the VM boots chalkd in maintenance mode on
  its pod's address, where the controller installs it.
- `service-lb` makes a Service of type LoadBalancer in front of one pool's VMs, and the Endpoint of
  the cluster with the address the load balancer got.

Apply them from the controller's release tag:

<!-- x-release-please-start-version -->
```console
$ kubectl apply -k 'https://github.com/chalkos-dev/chalkos-controller//examples/classes?ref=v0.6.0'
clusterrole.rbac.authorization.k8s.io/chalkos-controller-class-kubevirt-node created
clusterrole.rbac.authorization.k8s.io/chalkos-controller-class-service-lb created
provisionclass.fleet.chalkos.dev/kubevirt-node created
provisionclass.fleet.chalkos.dev/service-lb created
$ kubectl wait provisionclasses --all --for condition=Ready --timeout 5m
provisionclass.fleet.chalkos.dev/kubevirt-node condition met
provisionclass.fleet.chalkos.dev/service-lb condition met
$ kubectl get provisionclasses
NAME            READY   PERMITTED   OUTPUTS        AGE
kubevirt-node   True    True        ["Machine"]    12s
service-lb      True    True        ["Endpoint"]   12s
```
<!-- x-release-please-end -->

From a checkout of the repository, `kubectl apply -k examples/classes` applies the same classes.

The classes are examples to copy and adapt, such as for another network binding or a second
disk. Each comes with a ClusterRole labelled `fleet.chalkos.dev/aggregate-to-controller: "true"`
that grants the controller the kinds the class makes: VirtualMachines and reading pods for
`kubevirt-node`, Services for `service-lb`. A copy under a new name needs a ClusterRole under a new
name too. `PERMITTED` turns `True` once the controller holds every verb the class needs.
[How to write a class](../concepts/provisioning.md#how-to-write-a-class) describes how to write a
class of your own, and [The example classes](#the-example-classes) below lists their values.

## Give the cluster its secrets

A chalkos cluster's secrets are its cluster CA, its node issuer, the secret its nodes' recovery
keys derive from, and the materials its images declare, such as the Kubernetes CAs. The controller
keeps them in a Secret of the cluster's namespace, the secrets store, under the key
`secrets.json`. Without `spec.secrets` on the Cluster, the controller creates the store
`<cluster>-secrets` with a new cluster CA, as the end-to-end test lets it. Generating the file
yourself keeps a copy of the cluster CA outside the management cluster, so the nodes stay
reachable with chalkctl if the management cluster is lost.

Generate the secrets file of the cluster `prod`, of the flavor `k8s`:

```console
$ chalkctl gen secrets --cluster prod --flavor k8s --plaintext
the cluster files hold no Cluster prod; chalkctl secrets sync adds the materials its images declare
wrote prod.json: cluster prod, cluster CA chalkos cluster CA prod 2026-12 (sha256:6eed0266…)
wrote prod.pub.json
warning: prod.json holds the cluster's secrets unencrypted; protect it by other means, for example keep it out of version control with a .gitignore entry
```

The file holds no Kubernetes materials yet. The controller adds those the cluster's image declares
when it first reconciles the Cluster, and writes them into the same Secret. Put the file into a
Secret of the namespace `prod` under the key `secrets.json`, and keep `prod.json` in a safe
place, encrypted, or delete it:

```console
$ kubectl create namespace prod
namespace/prod created
$ kubectl create secret generic prod-secrets -n prod --from-file=secrets.json=prod.json
secret/prod-secrets created
```

The Cluster below names the Secret in `spec.secrets.secretRef`. The store holds the cluster CA's
key, so whoever reads the Secret administers every node of the cluster; grant `get` on it to the
controller and the cluster's administrators alone.
[The secrets store](../concepts/clusters.md#the-secrets-store) describes how the controller keeps
it in step.

## Apply the cluster

The cluster's objects live in the namespace `prod`. Save them as one file.

### The documents every node gets

MachineConfigs hold lists of chalkos config documents, which the Cluster and the pools name in
`configs`. The cluster's documents are the chalkos-k8s `Cluster`, which names the API
server's endpoint by reference to the Endpoint `api` that the Provision `prod-api` makes, and
pins every Kubernetes image by digest, and the `Flannel` document. The pools' documents make one
pool control planes and the other workers:

```yaml title="cluster.yaml"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: cluster, namespace: prod}
spec:
  documents:
    - apiVersion: k8s.chalkos.dev/v1alpha1
      kind: Cluster
      metadata: {name: default}
      spec:
        endpoint: {endpointRef: {name: api, port: apiserver}}
        images:
          apiServer: registry.k8s.io/kube-apiserver:v1.37.3@sha256:1a00343a748fe98faed757d719c4836465dfc63c96a6d3d07f2fc20397971773
          controllerManager: registry.k8s.io/kube-controller-manager:v1.37.3@sha256:93a91189c9d78dff3143362a1e475a3edd04e8f01b91e621f23fdac3dea7cf8d
          scheduler: registry.k8s.io/kube-scheduler:v1.37.3@sha256:baff652412202ea98dddc5caa2070800afb267374b3527b344105ae16689f933
          proxy: registry.k8s.io/kube-proxy:v1.37.3@sha256:bc290f252d4d1dbfd92dbfc66acf2d1f5a83855a0f3e2656e2acb0128dcfcea2
          etcd: registry.k8s.io/etcd:3.7.0-0@sha256:6ecefbe2510c4a30573a62a4d6dd175acf881ca67003fcd91849a16df7a724d5
          coredns: registry.k8s.io/coredns/coredns:v1.14.6@sha256:900f9c109f7a33545d3c811516e8376df9019147b750f5ce3e254468769176ea
          pause: registry.k8s.io/pause:3.10.2@sha256:f548e0e8e3dc1896ca956272154dde3314e8cc4fde0a57577ee9fa1c63f5baf4
          flannel: ghcr.io/flannel-io/flannel:v0.28.9@sha256:708a2c9c1cfbfe529d1dbb249cb7113af117f3ed26b5e3e4c8ee015e10555204
    # VXLAN between the VMs' pod addresses; 1400 leaves room under kind's 1500.
    - apiVersion: k8s.chalkos.dev/v1alpha1
      kind: Flannel
      metadata: {name: default}
      spec: {mtu: 1400}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: control-plane, namespace: prod}
spec:
  documents:
    - apiVersion: k8s.chalkos.dev/v1alpha1
      kind: Node
      metadata: {name: default}
      spec: {type: controlplane}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: workers, namespace: prod}
spec:
  documents:
    - apiVersion: k8s.chalkos.dev/v1alpha1
      kind: Node
      metadata: {name: default}
      spec: {type: worker}
---
```

### The Cluster and its pools

The Cluster names its flavor, the image `k8s` by tag and digest, its secrets store and the
cluster's MachineConfig. Each MachinePool names the image and its MachineConfig, and its
`nodeTemplate` gives every machine a `SystemDisk` document. `${machine.spec.facts.rootDisk}` reads
the fact `rootDisk: /dev/vda` that `kubevirt-node` sets on each Machine, so the node installs onto
the VM's one disk, with an 8 GB VAR partition:

```yaml title="cluster.yaml (continued)"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: prod, namespace: prod}
spec:
  flavor: k8s
  images:
    k8s: {source: {oci: "ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-kvm:v0.10.0@sha256:ec7f2d5fdf04ce1209a7ac48d6567ed628ecadaec5945060ba04d2e4465480d4"}}
  configs: [{name: cluster}]
  secrets:
    secretRef: {name: prod-secrets}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: control-plane, namespace: prod}
spec:
  clusterRef: {name: prod}
  imageName: k8s
  configs: [{name: control-plane}]
  nodeTemplate:
    - apiVersion: storage.chalkos.dev/v1alpha1
      kind: SystemDisk
      metadata: {name: system}
      spec:
        disk: {path: "${machine.spec.facts.rootDisk}"}
        var: {size: 8G}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: workers, namespace: prod}
spec:
  clusterRef: {name: prod}
  imageName: k8s
  configs: [{name: workers}]
  nodeTemplate:
    - apiVersion: storage.chalkos.dev/v1alpha1
      kind: SystemDisk
      metadata: {name: system}
      spec:
        disk: {path: "${machine.spec.facts.rootDisk}"}
        var: {size: 8G}
---
```

### The Provisions

A Provision asks for infrastructure of a class. `prod-api` makes the API's load balancer: it names
its Cluster in `clusterRef`, because it makes no Machines, and the backends are the control plane
pool's VMs. The two pool Provisions name their pool in `poolRef` and set `replicas`, which a
Provision of a pool requires. `bootDisk` names the `k8s-1-37-kvm-disk` containerDisk, the same
image as the Cluster's `k8s` packed for CDI, by its digest alone, because CDI's registry source
takes no tag next to a digest:

```yaml title="cluster.yaml (continued)"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Provision
metadata: {name: prod-api, namespace: prod}
spec:
  classRef: {name: service-lb}
  clusterRef: {name: prod}
  values:
    endpoint: api
    pool: control-plane
    ports: [{name: apiserver, port: 6443}]
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Provision
metadata: {name: prod-control-plane, namespace: prod}
spec:
  classRef: {name: kubevirt-node}
  poolRef: {name: control-plane}
  replicas: 1
  values:
    memory: 3Gi
    bootDisk: "docker://ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-kvm-disk@sha256:b64e274012af43e1a6b646531537c9237243a9a5328f4a95383d6e178c77a34e"
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Provision
metadata: {name: prod-workers, namespace: prod}
spec:
  classRef: {name: kubevirt-node}
  poolRef: {name: workers}
  replicas: 1
  values:
    memory: 2Gi
    bootDisk: "docker://ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-kvm-disk@sha256:b64e274012af43e1a6b646531537c9237243a9a5328f4a95383d6e178c77a34e"
```

Apply the file:

```console
$ kubectl apply -f cluster.yaml
machineconfig.fleet.chalkos.dev/cluster created
machineconfig.fleet.chalkos.dev/control-plane created
machineconfig.fleet.chalkos.dev/workers created
cluster.fleet.chalkos.dev/prod created
machinepool.fleet.chalkos.dev/control-plane created
machinepool.fleet.chalkos.dev/workers created
provision.fleet.chalkos.dev/prod-api created
provision.fleet.chalkos.dev/prod-control-plane created
provision.fleet.chalkos.dev/prod-workers created
```

## Watch the cluster come up

The cluster comes up in this order:

1. cloud-provider-kind gives the Service `prod-api` an address, and the Provision `prod-api`
   creates the Endpoint `prod-api` with it. The nodes' config names that Endpoint, so it must
   exist before any node's config builds, and the API server's certificate carries its address.
2. CDI imports the containerDisk into each VM's root disk, a DataVolume `<member>-root`, and the
   VMs boot. Each Machine appears once its virt-launcher pod runs, with the pod's IP as its
   address.
3. The controller reads each node in maintenance mode, trusts its certificate on first use, as the
   published images carry no Bootstrap CA, and installs it in place.
4. Once every node runs its image and config, the controller brings the cluster up: it bootstraps
   the control plane and joins the worker, as `chalkctl config apply` does.

Watch the Provisions, Machines (short name `cmach`), Endpoints (`cep`) and the Cluster. `kubectl get
chalkos -n prod` lists every chalkos kind at once. Early on, the VMs still import their
disks:

```console
$ kubectl get provisions,cmach,cep,clusters -n prod
NAME                                                 CLASS           POOL            REPLICAS   RUNNING   READY   AGE
provision.fleet.chalkos.dev/prod-api                 service-lb                                           True    40s
provision.fleet.chalkos.dev/prod-control-plane       kubevirt-node   control-plane   1          0         False   40s
provision.fleet.chalkos.dev/prod-workers             kubevirt-node   workers         1          0         False   40s

NAME                                  CLUSTER   ENDPOINT   ADDRESSES        AGE
endpoint.fleet.chalkos.dev/prod-api   prod      api        ["172.18.0.3"]   35s

NAME                             FLAVOR   READY   PAUSED   RUN   AGE
cluster.fleet.chalkos.dev/prod   k8s      True                   40s
```

A Provision's `Ready` condition says what it waits for. While a VM's pod does not run, the
`machines` resource of `kubevirt-node` is pending:

```console
$ kubectl get provision prod-workers -n prod -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
waiting for machines
```

Once the Machines exist, their `PHASE` moves from `Pending` through `Maintenance` and
`Installing` to `Running`, and `UP-TO-DATE` turns `True` when a node runs its desired image and
config:

```console
$ kubectl get cmach -n prod
NAME                       CLUSTER   POOL            ADDRESS       PHASE        UP-TO-DATE   AGE
prod-control-plane-x7k2q   prod      control-plane   10.200.0.21   Installing                3m
prod-workers-m4tzp         prod      workers         10.200.0.22   Maintenance               3m
```

The cluster is up when both Provisions are `Ready`, both Machines run, and the Cluster's
`Initialized` condition is `True` with the reason `Bootstrapped`:

```console
$ kubectl get provisions,cmach,cep,clusters -n prod
NAME                                                 CLASS           POOL            REPLICAS   RUNNING   READY   AGE
provision.fleet.chalkos.dev/prod-api                 service-lb                                           True    14m
provision.fleet.chalkos.dev/prod-control-plane       kubevirt-node   control-plane   1          1         True    14m
provision.fleet.chalkos.dev/prod-workers             kubevirt-node   workers         1          1         True    14m

NAME                                                  CLUSTER   POOL            ADDRESS       PHASE     UP-TO-DATE   AGE
machine.fleet.chalkos.dev/prod-control-plane-x7k2q   prod      control-plane   10.200.0.21   Running   True         13m
machine.fleet.chalkos.dev/prod-workers-m4tzp         prod      workers         10.200.0.22   Running   True         13m

NAME                                  CLUSTER   ENDPOINT   ADDRESSES        AGE
endpoint.fleet.chalkos.dev/prod-api   prod      api        ["172.18.0.3"]   14m

NAME                             FLAVOR   READY   PAUSED   RUN   AGE
cluster.fleet.chalkos.dev/prod   k8s      True                   14m
$ kubectl get cluster prod -n prod -o jsonpath='{.status.conditions[?(@.type=="Initialized")].reason}'
Bootstrapped
```

The Cluster's `READY` says that its objects build, which holds from the start. `RUN` shows the
state of the cluster's last delivery or upgrade, and stays empty after a bring-up alone.
[Runs](../concepts/runs.md) describes the Cluster's `Progressing` condition and its run record.

## Reach the cluster's API

The admin kubeconfig comes from the k8s flavor's `kubeconfig` operation, which issues a client
certificate from the cluster's Kubernetes CA. An Operation runs it and writes the kubeconfig into
a Secret the Operation owns:

```yaml title="kubeconfig.yaml"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: prod-kubeconfig, namespace: prod}
spec:
  clusterRef: {name: prod}
  run:
    operation: k8s/kubeconfig
    args: {user: admin, validity: 8h}
    outputs:
      kubeconfig: {secret: {name: prod-kubeconfig}}
```

```console
$ kubectl apply -f kubeconfig.yaml
operation.fleet.chalkos.dev/prod-kubeconfig created
$ kubectl wait cop/prod-kubeconfig -n prod --for=jsonpath='{.status.phase}'=Succeeded --timeout=5m
operation.fleet.chalkos.dev/prod-kubeconfig condition met
$ (umask 077; kubectl get secret prod-kubeconfig -n prod -o jsonpath='{.data.kubeconfig}' | base64 -d > prod.kubeconfig)
```

The kubeconfig's server is the Endpoint's address, the load balancer, so kubectl reaches the API
through the Service `prod-api`:

```console
$ kubectl --kubeconfig prod.kubeconfig config view -o jsonpath='{.clusters[0].cluster.server}'
https://172.18.0.3:6443
$ kubectl --kubeconfig prod.kubeconfig get nodes
NAME                       STATUS   ROLES           AGE   VERSION
prod-control-plane-x7k2q   Ready    control-plane   9m    v1.37.3
prod-workers-m4tzp         Ready    <none>          8m    v1.37.3
```

The Kubernetes nodes take their Machines' names. The certificate grants `cluster-admin` for 8
hours. A new kubeconfig needs a new Operation, or the same one deleted and applied again.
[Access](../concepts/access.md#who-may-run-what) describes who may run which operation, and
[Stale outputs](../concepts/stale-outputs.md) how the controller refreshes the kubeconfig after a
rotation of the Kubernetes CA.

## Scale and replace the workers

### Add a worker

A Provision of a pool has a scale subresource, so `kubectl scale` sets its `replicas`:

```console
$ kubectl scale provision/prod-workers -n prod --replicas=2
provision.fleet.chalkos.dev/prod-workers scaled
$ kubectl get provision prod-workers -n prod -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
1 of 2 members run
```

The new member gets a new name, `prod-workers-` and five random characters, and goes through the
same import, install and join. A name is never used twice. Scaling down removes the newest
member: the controller runs the cluster's `remove` phase on it, which drains the node, then deletes
its Machine and VM and retires its name.

```console
$ kubectl --kubeconfig prod.kubeconfig get nodes
NAME                       STATUS   ROLES           AGE   VERSION
prod-control-plane-x7k2q   Ready    control-plane   31m   v1.37.3
prod-workers-m4tzp         Ready    <none>          30m   v1.37.3
prod-workers-q9w2c         Ready    <none>          2m    v1.37.3
$ kubectl scale provision/prod-workers -n prod --replicas=1
provision.fleet.chalkos.dev/prod-workers scaled
```

### Replace a worker

The annotation `fleet.chalkos.dev/replace=true` on a Provision's Machine replaces it: a new member
joins first, and the old one is removed once the new one runs.

```console
$ kubectl annotate cmach prod-workers-m4tzp -n prod fleet.chalkos.dev/replace=true
machine.fleet.chalkos.dev/prod-workers-m4tzp annotated
```

A Machine of a Provision that you delete by hand is replaced too, under a new name.
[Members and scaling](../concepts/provisioning.md#members-and-scaling) lists the members' states.

## Remove the cluster

Delete the Cluster first, then the Provisions. With the whole cluster going, the Machines skip
the `remove` phase, and the Endpoint is no longer held by the nodes' config:

```sh
kubectl delete -n prod cluster/prod \
  provision/prod-control-plane provision/prod-workers provision/prod-api
kubectl wait -n prod --for=delete provision --all --timeout 15m
```

The VMs, their DataVolumes and PVCs, the Service and the Endpoint go with their Provisions.
Deleting a Cluster keeps its secrets store, because installed nodes trust its cluster CA. Once the
nodes are gone, delete the namespace, which takes the Secret `prod-secrets`, the MachineConfigs and
the pools with it:

```sh
kubectl delete namespace prod
```

To remove the management cluster too, delete the kind cluster, stop cloud-provider-kind, and
remove its load balancer containers, which run beside kind's node:

```sh
kind delete cluster --name chalkos
docker ps -aq --filter label=io.x-k8s.cloud-provider-kind.cluster=chalkos | xargs -r docker rm -f
```

## The example classes

### kubevirt-node

`kubevirt-node` makes, for each member of a pool, a KubeVirt VirtualMachine and a Machine of the
same name, and sets the fact `rootDisk: /dev/vda` on the Machine. Its values:

| Value | Default | Meaning |
|---|---|---|
| `bootDisk` | required | the image's containerDisk, `docker://<registry>/<repository>@sha256:<digest>` |
| `cpu` | `2` | virtual CPU cores |
| `memory` | `4Gi` | guest memory |
| `diskSize` | `20Gi` | the root disk's gross size; see [How big a VM's disk is](#how-big-a-vms-disk-is) |
| `storageClass` | `""` | the root disk's StorageClass; empty takes the cluster's default |
| `secureBoot` | `false` | UEFI Secure Boot, with SMM; see [How to turn Secure Boot on](#how-to-turn-secure-boot-on) |

A chalkos-k8s release publishes each KVM image twice: as the image a Cluster's `images` names, such
as `k8s-1-37-kvm`, and as a containerDisk with `-disk` appended, such as `k8s-1-37-kvm-disk`. CDI
imports the containerDisk into the VM's root disk, a DataVolume named `<member>-root`. The image
boots in maintenance mode, and the controller installs the node in place on the same disk, so the
VM has a single disk. The VM boots with UEFI, and keeps its EFI variables and its TPM in PVCs of
the StorageClass that the KubeVirt CR names in `vmStateStorageClass`.

The class labels the VM's pod with `fleet.chalkos.dev/cluster`, `fleet.chalkos.dev/pool` and
`fleet.chalkos.dev/machine`, and reads the running pod of each member through an `externalRef`.
A Machine's address is its pod's `status.podIP`; until the pod runs, the Machine's resource is
pending and the Machine waits. A restarted VM gets a new pod and so a new address, and the class
updates its Machine:

```console
$ kubectl -n prod get pods -l kubevirt.io=virt-launcher -L fleet.chalkos.dev/machine
NAME                                         READY   STATUS    RESTARTS   AGE   MACHINE
virt-launcher-prod-workers-m4tzp-q8d2x       3/3     Running   0          4m    prod-workers-m4tzp
$ kubectl -n prod get cmach prod-workers-m4tzp -o jsonpath='{.spec.address}'
10.200.0.22
```

A changed class takes effect on a VM's next restart: KubeVirt marks a running VM whose spec changed
as `RestartRequired` and does not restart it.

### service-lb

`service-lb` makes a Service of type LoadBalancer, named after the Provision, whose backends are
the virt-launcher pods of one pool, and an Endpoint of the cluster's config with the address the
load balancer got. A Provision of `service-lb` names its Cluster with `clusterRef`, because it
makes no Machines. Its values:

| Value | Default | Meaning |
|---|---|---|
| `endpoint` | required | the Endpoint document's name, which the cluster's config names in `endpointRef` fields |
| `pool` | required | the MachinePool whose machines are the backends |
| `ports` | required | the ports, each `{name, port}`; the Service forwards each to the same port |
| `loadBalancerIP` | `""` | the address to ask for; empty lets the load balancer choose |

The Endpoint exists once the load balancer has an address, before any backend runs. Until then
the Provision's `Ready` condition is `False` with reason `Pending` and the message
`waiting for endpoint`, the id of the resource that waits. A node's config that names the
Endpoint does not build without it, so the first control plane node waits for the address, and
its API server certificate carries it. The Service publishes no pod that is not ready, so traffic
goes to the control plane nodes whose pods are ready.

## Production networking

The pod network suits a test cluster, but a node's address changes whenever its VM restarts, and
passt lets nothing but the pod's own address reach the VM. In production, give the VMs a network
on which they keep their addresses and can hold VIPs announced by ARP or BGP:

- a secondary L2 network through [Multus](https://github.com/k8snetworkplumbingwg/multus-cni):
  KubeVirt's bridge binding to a Linux bridge on the hosts, or an OVN-Kubernetes `localnet` or
  `layer2` network;
- an OVN-Kubernetes primary user-defined network with KubeVirt's `l2bridge` binding, which keeps
  the VM on its primary network with a stable address on an L2 segment.

A copy of `kubevirt-node` for such a network changes the VM's `interfaces` and `networks`, and
takes the Machine's address from the VirtualMachineInstance's `status.interfaces` instead of the
pod's IP. KubeVirt's
[Interfaces and Networks](https://kubevirt.io/user-guide/network/interfaces_and_networks/)
describes the bindings.

The masquerade binding does not fit: it puts every VM behind NAT at the same address, 10.0.2.2, so
the kubelet inside each VM registers that address as its node IP.

## Notes

### How big a VM's disk is

`diskSize` of `kubevirt-node` is the root disk's gross size, 20Gi by default. It holds the image's
system region, about 7.4 GiB at chalkos's defaults, and the VAR partition that the pool's
`SystemDisk` asks for. 20Gi gives the guest 19.6 GiB, so `var: {size: 8G}` fits with room to spare.
A larger VAR, for more container images or etcd data, needs a larger `diskSize`: keep `diskSize`
at least 20Gi, and above the system region plus VAR.

### How to turn Secure Boot on

Secure Boot is off in `kubevirt-node` by default. KubeVirt's Secure Boot firmware has Microsoft's
keys enrolled, and the published chalkos-k8s images are signed with no key that firmware trusts,
so they would not boot with it. For images you sign with keys the firmware trusts, set
`secureBoot: true` in the Provision's `values`; the class then turns on Secure Boot and the SMM it
needs. The VMs have a persistent TPM in either case.

### Why everything is pinned by digest

The guide names every image by digest: the node image in the Cluster's `images`, the
containerDisk in `bootDisk`, and the Kubernetes images in the `Cluster` document. The controller
pins an image given by tag alone to the digest the tag names when it first reads it, and a tag that
moves later leaves the nodes where they are until you annotate the Cluster with
`fleet.chalkos.dev/resolve-images`, as
[Pinned images](../concepts/pinned-images.md) describes. A digest in the
manifest records which image runs where anyone reading the manifest sees it, and an upgrade is a
change of that digest. `bootDisk` takes the digest alone, because CDI's registry source takes no tag
next to it. The containerDisk's digest belongs to the same
release as the Cluster's image: a new chalkos-k8s release changes both.

### What the end-to-end test needed

The controller's end-to-end test runs these steps on one kind node with about 9 GiB of memory for
the VMs and the management cluster. It allows 40 minutes for the cluster to come up and for each
added or replaced worker to join. A slow registry pull or disk import is the usual reason a VM
takes longer.

## What next

- [Provisioning](../concepts/provisioning.md) describes classes and Provisions, and how to write a
  class for other infrastructure.
- [Clusters](../concepts/clusters.md) and [Runs](../concepts/runs.md) explain what happens after a
  change to the cluster's MachineConfigs or images.
- chalkos-k8s's [Configure Kubernetes](https://k8s.chalkos.dev/k8s/configure/) lists the documents
  a chalkos-k8s cluster takes, and
  [Upgrade Kubernetes](https://k8s.chalkos.dev/k8s/upgrade-kubernetes/) describes a move to a newer
  image.
