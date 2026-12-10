---
title: "Quick start"
description: "Install chalkos-controller with Helm, apply a chalkos-k8s cluster of machines that wait in maintenance mode, and watch the controller install and bring it up"
---

# Quick start

This page installs the controller with Helm, applies a chalkos-k8s cluster of two machines you
booted yourself, and watches the controller install the machines and bring the cluster up. To have
the controller make virtual machines instead, follow the [KubeVirt guide](../guides/kubevirt.md),
which runs the whole cluster on kind.

You need:

- a Kubernetes cluster, the management cluster, and kubectl and Helm for it;
- two machines that boot chalkos's installer, `chalkos-installer.iso`, and wait in maintenance
  mode at addresses the management cluster reaches, here `192.168.1.11` and `192.168.1.12`;
  chalkos-k8s's [Kubernetes on your own machines](https://k8s.chalkos.dev/guides/cluster-on-machines/)
  describes the installer and the disks;
- the reference of the image `k8s-1-37-metal` with its digest, from the notes of a chalkos-k8s
  release.

## Install the controller

<!-- x-release-please-start-version -->
```console
$ helm install chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
    --version 0.5.0 --namespace chalkos-system --create-namespace
$ kubectl label namespace chalkos-system pod-security.kubernetes.io/enforce=restricted
$ kubectl -n chalkos-system rollout status deployment/chalkos-controller
deployment "chalkos-controller" successfully rolled out
```
<!-- x-release-please-end -->

[Install](install.md) describes `install.yaml`, the other way to install, and how to verify a
release.

## Apply a cluster

A Cluster names the flavor and the image, a MachineConfig holds the chalkos-k8s documents every
node gets, and a MachinePool lists the two machines. The pool's `nodeTemplate` gives each machine
a `SystemDisk` document from the machine's `facts`. Without `spec.secrets`, the controller creates
the cluster's secrets store, `prod-secrets`, with a new cluster CA:

```yaml title="cluster.yaml"
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: prod, namespace: prod}
spec:
  flavor: k8s
  images:
    k8s: {source: {oci: "ghcr.io/chalkos-dev/chalkos-k8s/k8s-1-37-metal:<tag>@sha256:<digest>"}}
  files: [{machineConfigRef: {name: cluster}}]
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: cluster, namespace: prod}
spec:
  documents: |
    apiVersion: chalkos.dev/v1alpha1
    kind: Endpoint
    metadata: {name: api}
    spec:
      addresses: [192.168.1.11]
      ports: [{name: apiserver, port: 6443}]
    ---
    apiVersion: k8s.chalkos.dev/v1alpha1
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
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: cp, namespace: prod}
spec:
  documents: |
    apiVersion: k8s.chalkos.dev/v1alpha1
    kind: Node
    metadata: {name: default}
    spec: {type: controlplane}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachineConfig
metadata: {name: worker, namespace: prod}
spec:
  documents: |
    apiVersion: k8s.chalkos.dev/v1alpha1
    kind: Node
    metadata: {name: default}
    spec: {type: worker}
---
apiVersion: fleet.chalkos.dev/v1alpha1
kind: MachinePool
metadata: {name: servers, namespace: prod}
spec:
  clusterRef: {name: prod}
  imageName: k8s
  nodeTemplate:
    - apiVersion: storage.chalkos.dev/v1alpha1
      kind: SystemDisk
      metadata: {name: system}
      spec: {disk: {path: "${machine.spec.facts.rootDisk}"}}
  machines:
    cp1:
      address: 192.168.1.11
      facts: {rootDisk: /dev/disk/by-id/nvme-EXAMPLE_SSD_cp1}
      files: [{machineConfigRef: {name: cp}}]
    w1:
      address: 192.168.1.12
      facts: {rootDisk: /dev/disk/by-id/nvme-EXAMPLE_SSD_w1}
      files: [{machineConfigRef: {name: worker}}]
```

Replace the image reference, the addresses and the disks with yours, then apply the file:

```console
$ kubectl create namespace prod
namespace/prod created
$ kubectl apply -f cluster.yaml
cluster.fleet.chalkos.dev/prod created
machineconfig.fleet.chalkos.dev/cluster created
machineconfig.fleet.chalkos.dev/cp created
machineconfig.fleet.chalkos.dev/worker created
machinepool.fleet.chalkos.dev/servers created
```

The controller trusts each machine's certificate on first use and records its fingerprint. To pin
the fingerprint the console shows instead, set `fingerprint` on the machine's entry, as
[Trusting the node](../concepts/machines.md#trusting-the-node) describes.

## Watch the cluster come up

The controller installs each machine, and once both run their image and config, brings the
cluster up:

```console
$ kubectl get cmach -n prod -w
NAME   CLUSTER   POOL      ADDRESS        PHASE         UP-TO-DATE   AGE
cp1    prod      servers   192.168.1.11   Maintenance                5s
w1     prod      servers   192.168.1.12   Maintenance                5s
cp1    prod      servers   192.168.1.11   Installing                 8s
w1     prod      servers   192.168.1.12   Installing                 8s
cp1    prod      servers   192.168.1.11   Running       True         3m
w1     prod      servers   192.168.1.12   Running       True         3m
$ kubectl get cluster prod -n prod -o jsonpath='{.status.conditions[?(@.type=="Initialized")].reason}'
Bootstrapped
```

A Machine's `Installed` condition says why an install waits, and the Cluster's `Ready` and
`Progressing` conditions why the cluster does not build or come up;
[Conditions](../reference/conditions.md) lists their reasons. The
[KubeVirt guide](../guides/kubevirt.md#reach-the-clusters-api) shows how to fetch a kubeconfig
with an Operation.

## What next

- [Clusters](../concepts/clusters.md) describes how the controller builds the cluster and keeps its
  secrets store.
- [Runs](../concepts/runs.md) describes how a change of a MachineConfig or an image reaches the
  nodes.
- [Operations](../concepts/operations.md) describes rotations, revocations and node removals.
