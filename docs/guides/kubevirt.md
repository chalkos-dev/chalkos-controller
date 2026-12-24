---
title: "KubeVirt"
description: "Run a chalkos-k8s cluster of KubeVirt virtual machines with chalkos-controller: run the KubeVirt example with one script, or install the controller and its example classes, apply a Cluster, pools and Provisions by hand, then reach, scale and remove the cluster"
---

# KubeVirt

This guide runs a [chalkos-k8s](https://k8s.chalkos.dev/) cluster inside another Kubernetes
cluster, the management cluster. The controller makes one KubeVirt virtual machine per node, boots
each from the published `k8s-1-37-kvm` image of chalkos-k8s v0.10.0, installs it and brings the
cluster up. A Service of type LoadBalancer in front of the control planes carries the
cluster's API. At the end you read the cluster's nodes through that load balancer, add a worker,
drain a VM host so that its worker is replaced on another host, hold a worker for maintenance, and
remove everything again.

The manifests are the files of
[`examples/kubevirt`](https://github.com/chalkos-dev/chalkos-controller/tree/main/examples/kubevirt)
in the controller's repository, which this guide includes as they are. The controller's end-to-end
test runs on the same files, with kind as the management cluster, as this guide does.
[Run the example](#run-the-example) brings everything up with one script; the sections after it
take the same steps by hand. Plan about an hour: the VMs import their disks, install and bring the
cluster up within the 40 minutes the end-to-end test allows for it.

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
- about 12 GiB of free memory: the control plane VM takes 3 GiB, the worker 2 GiB, a second worker
  or a replacement another 2 GiB, and the four kind nodes, KubeVirt and the controller the rest;
- inotify limits of at least kind's recommendation, since each kind node runs a virt-handler:
  `sudo sysctl -w fs.inotify.max_user_instances=512 fs.inotify.max_user_watches=524288`;
- free disk for two to three VM disks of 20 GiB each, which kind's local-path StorageClass keeps
  on the host's disk;
- kubectl, Helm,
  [kind](https://kind.sigs.k8s.io/) and
  [cloud-provider-kind](https://github.com/kubernetes-sigs/cloud-provider-kind);
- chalkctl of chalkos v0.27.0, the chalkos release chalkos-k8s v0.10.0 builds on.

The end-to-end test installs the same KubeVirt and CDI releases as this guide, and takes kind and
cloud-provider-kind from the nixpkgs that the chalkos flake pins. chalkctl is needed only to
[give the cluster its own secrets](#give-the-cluster-its-own-secrets), and comes from the chalkos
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

The steps run from a checkout of the controller's repository at the release this guide belongs to:

<!-- x-release-please-start-version -->
```sh
git clone --branch v0.9.2 https://github.com/chalkos-dev/chalkos-controller
cd chalkos-controller
```
<!-- x-release-please-end -->

## Run the example

`examples/kubevirt/run.sh up` takes every step of the sections below up to
[Watch the cluster come up](#watch-the-cluster-come-up): it creates the kind cluster
`chalkos-example`, starts cloud-provider-kind in the background, installs KubeVirt, CDI, the
controller's release and the example classes, and applies the cluster `prod`. It writes the output
of each command to `run.log` in its work directory, and prints that log's end when a command fails:

```console
--8<-- "docs/includes/kubevirt-run-up.txt:before"
--8<-- "docs/includes/kubevirt-run-up.txt:controller"
--8<-- "docs/includes/kubevirt-run-up.txt:after"
```

It takes a few minutes, most of them waiting for KubeVirt and CDI to become available.

`nix run .#kubevirt-example -- up` runs the same script with the kind, kubectl and
cloud-provider-kind of the flake's nixpkgs. The script reads the releases it installs from
`examples/kubevirt/versions.env`:

```sh title="examples/kubevirt/versions.env"
--8<-- "examples/kubevirt/versions.env"
```

From here, [Watch the cluster come up](#watch-the-cluster-come-up) and the sections after it apply
as they are. `down` deletes the kind cluster, stops cloud-provider-kind and removes its load
balancer containers:

```console
$ examples/kubevirt/run.sh down
kind: deleted cluster chalkos-example; cloud-provider-kind stopped; load balancer containers removed
```

| Variable | Default | Meaning |
| --- | --- | --- |
| `CLUSTER` | `chalkos-example` | the kind cluster's name |
| `CONTROLLER_IMAGE_ARCHIVE` | unset | load this image archive into kind and install `config/default` of the checkout, in place of the release's `install.yaml`; the end-to-end test sets it |
| `SKIP_CLUSTER` | unset | stop before applying `cluster/`; the end-to-end test applies it itself |
| `WORKDIR` | `$TMPDIR/<cluster>` | `run.log`, and cloud-provider-kind's log and pid |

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
mode on the nodes that run VMs.

### Why kind's pod and service subnets move

The VMs run Kubernetes themselves, with the chalkos-k8s defaults: pods in `10.244.0.0/16` and
services in `10.96.0.0/12`. kind uses the same ranges by default. Each VM takes its address from
the management cluster's pod range, so the management cluster's ranges must stay clear of the
inner cluster's: an inner pod or service address that equals an outer one leaves the VM two routes
to it. The example's kind config moves kind's ranges to `10.200.0.0/16` and `10.201.0.0/16`. On
another management cluster, either keep its ranges clear of the inner ones, or set `podCIDRs` and
`serviceCIDRs` in the inner `Cluster` document, which chalkos-k8s's
[Kinds](https://k8s.chalkos.dev/reference/kinds/) lists.

## Create the management cluster

The kind config makes a control-plane node and three workers that host the VMs. Each worker has
`/dev/kvm` mounted, so that KubeVirt never falls back to emulation, and a label that names the pool
whose VMs it hosts: one worker for the control plane, two for the workers, so that a worker's VM
has another host to move to when its host drains. The control-plane node keeps no taint and runs
the controller and KubeVirt's and CDI's own pods. The config also moves the pod and service ranges:

```yaml title="examples/kubevirt/kind.yaml"
--8<-- "examples/kubevirt/kind.yaml"
```

Create the cluster, and start cloud-provider-kind in a second terminal. It runs in the foreground
and gives each Service of type LoadBalancer an address on kind's Docker network, which the host
reaches:

```sh
kind create cluster --name chalkos --config examples/kubevirt/kind.yaml --wait 3m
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
without `vmStateStorageClass`, KubeVirt refuses persistent TPMs. CDI uses kind's `standard` class
as the default StorageClass. Its feature gate `HonorWaitForFirstConsumer` makes an import wait for
the VM's pod and run on that pod's node, so a local-path root disk lands on the node that runs its
VM. Both CRs place KubeVirt's and CDI's own pods on the control-plane node, so that draining a node
that hosts VMs evicts only the VMs:

```yaml title="examples/kubevirt/kubevirt.yaml"
--8<-- "examples/kubevirt/kubevirt.yaml"
```

```sh
kubectl apply -f examples/kubevirt/kubevirt.yaml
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
    --version 0.9.2 --namespace chalkos-system --create-namespace
Pulled: ghcr.io/chalkos-dev/charts/chalkos-controller:0.9.2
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
kubectl apply -f https://github.com/chalkos-dev/chalkos-controller/releases/download/v0.9.2/install.yaml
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
$ kubectl apply -k 'https://github.com/chalkos-dev/chalkos-controller//examples/kubevirt/classes?ref=v0.9.2'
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

From the checkout, `kubectl apply -k examples/kubevirt/classes` applies the same classes.

The classes are examples to copy and adapt, such as for another network binding or a second
disk. Each comes with a ClusterRole labelled `fleet.chalkos.dev/aggregate-to-controller: "true"`
that grants the controller the kinds the class makes: VirtualMachines and reading pods for
`kubevirt-node`, Services for `service-lb`. A copy under a new name needs a ClusterRole under a new
name too. `PERMITTED` turns `True` once the controller holds every verb the class needs.
[How to write a class](../concepts/provisioning.md#how-to-write-a-class) describes how to write a
class of your own, and [The example classes](#the-example-classes) below lists their values.

## Give the cluster its own secrets

This step is optional. A chalkos cluster's secrets are its cluster CA, its node issuer, the secret
its nodes' recovery keys derive from, and the materials its images declare, such as the Kubernetes
CAs. The controller keeps them in a Secret of the cluster's namespace, the secrets store, under the
key `secrets.json`. The example's Cluster has no `spec.secrets`, so the controller creates the
store `prod-secrets` with a new cluster CA, as the end-to-end test lets it. Generating the file
yourself keeps a copy of the cluster CA outside the management cluster, so the nodes stay reachable
with chalkctl if the management cluster is lost.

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
Secret of the namespace `prod` under the key `secrets.json`, before the cluster is applied, and keep
`prod.json` in a safe place, encrypted, or delete it:

```console
$ kubectl create namespace prod
namespace/prod created
$ kubectl create secret generic prod-secrets -n prod --from-file=secrets.json=prod.json
secret/prod-secrets created
```

[Apply the cluster](#apply-the-cluster) then names the Secret in the Cluster's
`spec.secrets.secretRef`. The store holds the cluster CA's key, so whoever reads the Secret
administers every node of the cluster; grant `get` on it to the controller and the cluster's
administrators alone. [The secrets store](../concepts/clusters.md#the-secrets-store) describes how
the controller keeps it in step.

## Apply the cluster

The cluster's objects live in the namespace `prod`, in the example's `cluster/` kustomization:

- MachineConfigs hold lists of chalkos config documents, which the Cluster and the pools name in
  `configs`. The cluster's documents are the chalkos-k8s `Cluster`, which names the API server's
  endpoint by reference to the Endpoint `api` that the Provision `prod-api` makes and pins every
  Kubernetes image by digest, and the `Flannel` document. The pools' documents make one pool
  control planes and the other workers.
- The Cluster names its flavor, the image `k8s` by tag and digest, and the cluster's
  MachineConfig.
- Each MachinePool names the image and its MachineConfig, and its `nodeTemplate` gives every
  machine a `SystemDisk` document. `${machine.spec.facts.rootDisk}` reads the fact
  `rootDisk: /dev/vda` that `kubevirt-node` sets on each Machine, so the node installs onto the VM's
  one disk, with an 8 GB VAR partition.
- A Provision asks for infrastructure of a class. `prod-api` makes the API's load balancer: it
  names its Cluster in `clusterRef`, because it makes no Machines, and the backends are the control
  plane pool's VMs. The two pool Provisions name their pool in `poolRef` and set `replicas`, which a
  Provision of a pool requires. `bootDisk` names the `k8s-1-37-kvm-disk` containerDisk, the same
  image as the Cluster's `k8s` packed for CDI, by its digest alone, because CDI's registry source
  takes no tag next to a digest.

```yaml title="examples/kubevirt/cluster/cluster.yaml"
--8<-- "examples/kubevirt/cluster/cluster.yaml"
```

Apply the kustomization:

```console
$ kubectl apply -k examples/kubevirt/cluster
namespace/prod created
cluster.fleet.chalkos.dev/prod created
machineconfig.fleet.chalkos.dev/cluster created
machineconfig.fleet.chalkos.dev/control-plane created
machineconfig.fleet.chalkos.dev/workers created
machinepool.fleet.chalkos.dev/control-plane created
machinepool.fleet.chalkos.dev/workers created
provision.fleet.chalkos.dev/prod-api created
provision.fleet.chalkos.dev/prod-control-plane created
provision.fleet.chalkos.dev/prod-workers created
```

With a secrets file of your own in the Secret `prod-secrets`, name it on the Cluster right after.
Until then the Cluster's `SecretsReady` condition is `False` with reason `SecretsInvalid`, because
the controller takes no Secret named `<cluster>-secrets` that it did not create, and it leaves the
Secret as it is:

```console
$ kubectl patch cluster prod -n prod --type merge -p '{"spec":{"secrets":{"secretRef":{"name":"prod-secrets"}}}}'
cluster.fleet.chalkos.dev/prod patched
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

```yaml title="examples/kubevirt/cluster/kubeconfig.yaml"
--8<-- "examples/kubevirt/cluster/kubeconfig.yaml"
```

The Operation is no part of the `cluster/` kustomization, because the operation needs a cluster that
is up. Apply it once the cluster is:

```console
$ kubectl apply -f examples/kubevirt/cluster/kubeconfig.yaml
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

The annotation `fleet.chalkos.dev/replace` on a Provision's Machine replaces it; its value is the
reason, and `true` reads as "requested with fleet.chalkos.dev/replace". A new member joins first,
and the old one is removed once the new one joined the cluster:

```console
$ kubectl annotate cmach prod-workers-m4tzp -n prod fleet.chalkos.dev/replace=true
machine.fleet.chalkos.dev/prod-workers-m4tzp annotated
```

A Machine of a Provision that you delete by hand is replaced too, under a new name.
[Replacing and disrupting machines](../concepts/disruptions.md#how-a-replacement-runs) explains the
order and the members' states.

## Evacuate a host

A drain of a management cluster node that runs a VM replaces that VM's machine. `kubevirt-node`
gives its VMs the eviction strategy `External`, so KubeVirt neither evicts nor migrates a VM
whose host drains. It refuses the eviction of the VM's launcher pod and records the drain in the
VM instance's `status.evacuationNodeName`. The class renders that as a replace request on the
Machine. The Provision then adds a member, whose VM runs on another host of the pool, and
removes the old member once the new one joined. With the old VM gone, the drain finishes.

The transcripts in this section and the next come from the controller's end-to-end test, which
runs this example on a kind cluster named `chalkos-e2e`, so its hosts are `chalkos-e2e-worker`
to `chalkos-e2e-worker3`. On a kind cluster made with `--name chalkos` they are `chalkos-worker` to
`chalkos-worker3`.

Find the host of the worker's VM:

```console
$ kubectl get vmi -n prod -o custom-columns=NAME:.metadata.name,NODE:.status.nodeName,EVACUATING:.status.evacuationNodeName,PHASE:.status.phase
NAME                       NODE                  EVACUATING   PHASE
prod-control-plane-bjtvb   chalkos-e2e-worker    <none>       Running
prod-workers-64jb9         chalkos-e2e-worker3   <none>       Running
```

Drain it. The drain retries the eviction every five seconds, and KubeVirt's eviction webhook
refuses each attempt until the VM is gone:

```console
$ kubectl drain chalkos-e2e-worker3 --ignore-daemonsets --delete-emptydir-data --timeout 40m
node/chalkos-e2e-worker3 cordoned
Warning: ignoring DaemonSet-managed Pods: kube-system/kindnet-f5hzp, kube-system/kube-proxy-k6lm9, kubevirt/virt-handler-hxt2r
evicting pod prod/virt-launcher-prod-workers-64jb9-5znct
error when evicting pods/"virt-launcher-prod-workers-64jb9-5znct" -n "prod" (will retry after 5s): admission webhook "virt-launcher-eviction-interceptor.kubevirt.io" denied the request: Eviction triggered evacuation of VMI "prod/prod-workers-64jb9"
evicting pod prod/virt-launcher-prod-workers-64jb9-5znct
error when evicting pods/"virt-launcher-prod-workers-64jb9-5znct" -n "prod" (will retry after 5s): admission webhook "virt-launcher-eviction-interceptor.kubevirt.io" denied the request: Evacuation in progress: Eviction triggered evacuation of VMI "prod/prod-workers-64jb9"
…
evicting pod prod/virt-launcher-prod-workers-64jb9-5znct
node/chalkos-e2e-worker3 drained
```

Meanwhile, in a second terminal, the Machine carries the request, and the new member's VM is
made:

```console
$ kubectl get cmach prod-workers-64jb9 -n prod -o jsonpath='{.metadata.annotations}'
{"fleet.chalkos.dev/replace-requested":"evacuating from chalkos-e2e-worker3"}
$ kubectl get provision prod-workers -n prod \
    -o jsonpath='{range .status.members[*]}{.name} {.state} {.replaces} {.replaceReason}{"\n"}{end}'
prod-workers-64jb9 Running  evacuating from chalkos-e2e-worker3
prod-workers-94255 Pending prod-workers-64jb9
```

In the test, the new VM ran on `chalkos-e2e-worker2` 45 seconds later, the new member joined the
cluster two minutes after that, and the drain finished about three minutes after it started. The
Provision's events record both steps:

```console
$ kubectl get events -n prod --sort-by .lastTimestamp \
    --field-selector involvedObject.name=prod-workers,involvedObject.kind=Provision
LAST SEEN   TYPE     REASON     OBJECT                   MESSAGE
9m48s       Normal   Surge      provision/prod-workers   prod-workers-94255 replaces prod-workers-64jb9: evacuating from chalkos-e2e-worker3
7m2s        Normal   Replaced   provision/prod-workers   prod-workers-94255 joined; prod-workers-64jb9 is removed
```

Make the host schedulable again once the drain is done:

```console
$ kubectl uncordon chalkos-e2e-worker3
node/chalkos-e2e-worker3 uncordoned
```

Three things to know about evacuations:

- A started drain commits the VM to its replacement. KubeVirt keeps `evacuationNodeName` until the
  VM instance is gone, even after the drain was cancelled and the host uncordoned.
- A restart of the VM drops the request, because the new VM instance starts without
  `evacuationNodeName`. The machine is replaced all the same: if the new member exists already, its
  replacement completes, and otherwise the restarted VM's new Pod IP is a new address, which
  replaces an installed node, as [Address changes](../concepts/disruptions.md#address-changes)
  describes.
- While the controller is down, nothing renders the request and nothing is replaced, so KubeVirt
  keeps refusing the eviction and the drain waits for the controller.

A drain of the control plane's host replaces the control plane the same way, provided the pool's
hosts have room for a second control plane VM: the old one is removed only once the new one is an
etcd voter. The example's control-plane pool has a single host, so a drain of that host waits:
the new VM has no host to run on.

## Hold a node for maintenance

A disrupt request holds a node in place while you work on it. The controller runs the flavor's
steps before a reboot, which for chalkos-k8s cordon and drain the node in the workload cluster
and, on a control plane, guard etcd's quorum, and then approves the work. Once you remove the
request, it waits for the node to be back and uncordons it. Annotate the Machine with the reason:

```console
$ kubectl annotate cmach prod-workers-94255 -n prod fleet.chalkos.dev/disrupt=e2e
machine.fleet.chalkos.dev/prod-workers-94255 annotated
$ kubectl wait cmach/prod-workers-94255 -n prod --timeout 10m \
    --for=jsonpath='{.status.conditions[?(@.type=="Disruption")].reason}'=Approved
machine.fleet.chalkos.dev/prod-workers-94255 condition met
```

The Operation `prod-workers-94255-disrupt` holds the node and the cluster's Lease, so no run
reboots another node meanwhile. The node is cordoned in the workload cluster:

```console
$ kubectl get lease chalkos-cluster-prod -n prod -o jsonpath='{.spec.holderIdentity}'
controller/chalkos-controller-8b6947b86-x4ctc/prod-workers-94255-disrupt#1-XZ7TML4S
$ kubectl --kubeconfig prod.kubeconfig get node prod-workers-94255 -o jsonpath='{.spec.unschedulable}'
true
```

The node may go down now. On the pod network, though, a restarted VM comes back with a new Pod
IP, and a new address replaces the machine, as
[Address changes](../concepts/disruptions.md#address-changes) describes. In this example a hold
therefore suits work that keeps the VM running, or a network on which a VM keeps its address.
Remove the request when the work is done, and wait for the release:

```console
$ kubectl annotate cmach prod-workers-94255 -n prod fleet.chalkos.dev/disrupt-
machine.fleet.chalkos.dev/prod-workers-94255 annotated
$ kubectl wait cmach/prod-workers-94255 -n prod --timeout 20m \
    --for=jsonpath='{.status.conditions[?(@.type=="Disruption")].reason}'=Done
machine.fleet.chalkos.dev/prod-workers-94255 condition met
```

In the test, the request took three minutes from the annotation to `Done`, most of it for the
drain. The example's single control plane is held only when the Cluster allows disruption:
chalkos-k8s's `etcd-quorum` gate is disruptive with fewer than three etcd voters. Without
`spec.rollout.allowDisruption: true` on the Cluster, its Machine stays `Pending` with the gate's
reason and the field to set. With it, the hold goes ahead, and the cluster's API is down until
the node is back and released.
[How a disruption runs](../concepts/disruptions.md#how-a-disruption-runs) describes each step and
what happens when one fails.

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
remove its load balancer containers, which run beside kind's node. For a management cluster that
`run.sh up` made, `examples/kubevirt/run.sh down` does the same.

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
| `nodeSelector` | none | the labels of the hosts the pool's VMs run on; none lets them run on any host |
| `hostSpread` | `ScheduleAnyway` | how strictly the pool's VMs spread over hosts, with at most one VM more on one host than on another: `ScheduleAnyway` prefers it, `DoNotSchedule` requires it |

A chalkos-k8s release publishes each KVM image twice: as the image a Cluster's `images` names, such
as `k8s-1-37-kvm`, and as a containerDisk with `-disk` appended, such as `k8s-1-37-kvm-disk`. CDI
imports the containerDisk into the VM's root disk, a DataVolume named `<member>-root`. The image
boots in maintenance mode, and the controller installs the node in place on the same disk, so the
VM has a single disk. The VM boots with UEFI, and keeps its EFI variables and its TPM in PVCs of
the StorageClass that the KubeVirt CR names in `vmStateStorageClass`.

The class labels the VM's pod with `fleet.chalkos.dev/cluster`, `fleet.chalkos.dev/pool` and
`fleet.chalkos.dev/machine`, and reads the running pod of each member through an `externalRef`.
A Machine's address is its pod's `status.podIP`; until the pod runs, the Machine's resource is
pending and the Machine waits. A restarted VM gets a new pod and so a new address. Before its node
is installed, the class updates the Machine's address; after that, the new address replaces the
machine, as [Address changes](../concepts/disruptions.md#address-changes) describes:

```console
$ kubectl -n prod get pods -l kubevirt.io=virt-launcher -L fleet.chalkos.dev/machine
NAME                                         READY   STATUS    RESTARTS   AGE   MACHINE
virt-launcher-prod-workers-m4tzp-q8d2x       3/3     Running   0          4m    prod-workers-m4tzp
$ kubectl -n prod get cmach prod-workers-m4tzp -o jsonpath='{.spec.address}'
10.200.0.22
```

The class also reads the pool's VM instances, and renders a drain of a VM's host as a replace
request, as [Evacuate a host](#evacuate-a-host) shows. `hostSpread` spreads a pool's VMs over its
hosts, with a skew of at most one: no host runs two VMs of the pool more than another, so that one
drain takes as few control planes as the hosts allow. With `DoNotSchedule`, the skew is a hard
limit: a new VM fits only on a host that runs as few of the pool's VMs as any host does. The
drained host counts with its old VM while it is cordoned, so when every host left runs more of the
pool's VMs than the drained host, the new VM stays `Pending`, the old member stays, and the drain
waits. The default `ScheduleAnyway` prefers the least loaded host left, and places the replacement
in any case.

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

The controller's end-to-end test runs these steps, with `run.sh up` and the example's files, on
the example's four kind nodes. At their peak, with three VMs and a replacement starting, the kind
nodes used about 12.5 GiB of memory, page cache included. It allows 40 minutes for the cluster to
come up and for each added or replaced worker to join. A slow registry pull or disk import is the
usual reason a VM takes longer.

## What next

- [Provisioning](../concepts/provisioning.md) describes classes and Provisions, and how to write a
  class for other infrastructure.
- [Clusters](../concepts/clusters.md) and [Runs](../concepts/runs.md) explain what happens after a
  change to the cluster's MachineConfigs or images.
- chalkos-k8s's [Configure Kubernetes](https://k8s.chalkos.dev/k8s/configure/) lists the documents
  a chalkos-k8s cluster takes, and
  [Upgrade Kubernetes](https://k8s.chalkos.dev/k8s/upgrade-kubernetes/) describes a move to a newer
  image.
