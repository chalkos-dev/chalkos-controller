---
title: "Clusters as objects"
description: "Chapter 1 of the course: how the controller's kinds mirror chalkctl's cluster files, and why a run means the same in both tools"
---

# Clusters as objects

Chapter 1 of [the course](../index.md#the-course). It takes about 40 minutes: 15 for this page
and 25 for its readings. The homework is optional.

## The problem

chalkctl runs a cluster from a workstation. An operator edits the cluster files and runs a
command, and chalkctl delivers config, upgrades images or rotates a CA. Between two commands
nothing happens. A node that drifts stays as it is, and a machine that dies is replaced by hand.

A controller closes that gap and opens another. A second program that changes nodes can come to
mean something else by a cluster. It can order an upgrade in another way, skip a gate of the
flavor, or call a node up to date that chalkctl would change.

chalkos-controller therefore adds no second meaning. It reads the cluster from Kubernetes objects
instead of files, and runs it with the code that chalkctl runs. This chapter shows where the two
tools are the same code and where they have to differ. It also maps the controller's parts to the
other six chapters.

## The picture

- A cluster has one model and two forms. `Cluster`, `MachinePool`, `Machine` and `MachineConfig`
  are kinds of `fleet.chalkos.dev/v1alpha1` in a cluster file and in the API server. Their Go
  types are in chalkos, in `pkg/fleet/v1alpha1`, and the controller's CRDs are generated from
  them.
- The controller converts, and models nothing of its own. It lists the objects that name a
  Cluster and turns each into the document that chalkctl would read from a file. chalkos's
  `fleet.Read` builds a `fleet.Cluster` from those documents. That is the type chalkctl gets from
  `fleet.Load`, and the one every function of the SDK takes.
- Each tool refuses what only the other can read. The API server refuses a field that names a
  local file. chalkctl refuses the controller's own kinds and `spec.paused`. A document therefore
  never asks for something that its reader ignores.
- An executor is what stands around the engine. The plan of a run, its waves, the fencing tokens
  and each node's steps belong to the engine, which
  [Upgrades, rollback and runs](https://chalkos.dev/how-it-works/course/upgrades-rollback-and-runs/)
  of the chalkos course follows. The two executors differ in where they find the cluster, its
  secrets, the run's record and the lock.
- The flavor comes from the image. The controller links no flavor. It reads the contract of each
  image from its registry: the schemas, the hook table, the orchestration descriptor with its
  operations, and the materials the image declares. A new release of a flavor needs no release of
  the controller.

The engine takes the same four things from each executor, and each finds them in another place:

| The engine needs | chalkctl | chalkos-controller |
| --- | --- | --- |
| The cluster | `fleet.Load` on the cluster files | `kube.List` and `fleet.Read` on the objects |
| The secrets | a secrets file | the same file, in the key `secrets.json` of a Secret |
| The run's record | `runs/<cluster>.json` | the Cluster's `status.run` |
| The lock | the run lock, a file beside the record | the Lease `chalkos-cluster-<cluster>` |

A pool shows the two forms. In a cluster file it names config files by their paths. As an object
it names MachineConfigs, because the controller has no file system to read them from:

=== "Cluster file"

    ```yaml
    apiVersion: fleet.chalkos.dev/v1alpha1
    kind: MachinePool
    metadata: {name: workers}
    spec:
      clusterRef: {name: prod}
      imageName: k8s-metal
      files: [workers.yaml]
      machines:
        node1: {address: 192.168.1.11, files: [nodes/node1.yaml]}
    ```

=== "Object"

    ```yaml
    apiVersion: fleet.chalkos.dev/v1alpha1
    kind: MachinePool
    metadata: {name: workers, namespace: chalkos}
    spec:
      clusterRef: {name: prod}
      imageName: k8s-metal
      configs: [{name: prod-workers}]
      machines:
        node1: {address: 192.168.1.11, configs: [{name: prod-nodes-node1}]}
    ```

The API server refuses the first form, once for each `files`:

```text
MachinePool.fleet.chalkos.dev "workers" is invalid: [spec.files: Invalid value: files is resolved by chalkctl; use chalkctl cluster import, spec.machines[node1].files: Invalid value: files is resolved by chalkctl; use chalkctl cluster import]
```

Choose a kind on the right to read what it holds and what its twin on the left is. The rows
below the kinds are the two executors, the SDK that both link, and what the SDK reaches.

<figure class="course-figure" id="fig-twins">
--8<-- "docs/concepts/course/figures/objects-twins.svg"
<figcaption>Cluster files and the controller's objects side by side, the two executors that read them, and the one SDK below both.</figcaption>
</figure>

<div class="course-explore" data-figure="fig-twins" markdown>

Cluster { data-part="obj-cluster" data-lit="files-cluster f-same" }
:   `spec` holds the flavor, the images by name, the MachineConfigs every node gets, where the
    secrets are and the defaults of a run. A file names a secrets file in `secrets.file`. An
    object names a Secret in `secrets.secretRef`, or nothing, and the controller then keeps the
    secrets in `<cluster>-secrets`. The object adds `paused`, and the controller writes its
    `status`: the members, the pinned images, the trust and the last run.

MachinePool { data-part="obj-pool" data-lit="files-pool obj-machine f-same" }
:   `spec` names the pool's Cluster in `clusterRef`, an image of the Cluster's catalogue in
    `imageName`, the pool's MachineConfigs, a `nodeTemplate` that is rendered once for each
    machine, and `machines` by name. For each entry of `machines` the MachinePool reconciler
    creates a Machine that the pool owns, and sets its spec back to the entry after an edit. The
    controller leaves such a Machine out when it builds the cluster, because the pool's entry
    declares the node already.

Machine { data-part="obj-machine" data-lit="files-machine f-same nodes" }
:   One node in a document of its own: the fields of a pool's entry, with `clusterRef` and
    `poolRef`. Its name is the node's name. The object adds `fingerprint`, which pins the
    certificate that a node presents in maintenance mode. The controller writes what it reads
    from the node into `status`.
    [Chapter 2](reading-installing-and-trusting-nodes.md) follows a Machine to an installed node.

MachineConfig { data-part="obj-config" data-lit="files-config f-same standins" }
:   A list of config documents, which a Cluster, a pool or a machine names in `configs`. In
    cluster files each of the three can also name config files in `files`.
    `chalkctl cluster import` turns each config file into a MachineConfig named
    `<cluster>-<path>`. It moves the values of Secret documents into a Secret, and the documents
    then name their values as `kubernetes://<secret>/<key>`.

Operation { data-part="obj-operation" data-lit="commands f-request" }
:   One request on one cluster that no drift starts: a rotation, a change of the revocation
    lists, a node's removal, a renewal of node certificates or an operation of the flavor.
    chalkctl has a command for each, such as `chalkctl rotate` and `chalkctl node remove`, and
    refuses the kind in a cluster file. The controller runs the request through the SDK functions
    that the command calls. [Chapter 5](operations-and-maintenance-jobs.md) follows a rotation.

Endpoint { data-part="obj-endpoint" data-lit="obj-provision nodes" }
:   An address of the cluster, such as its load balancer's. The controller turns each Endpoint
    into an `Endpoint` document of `chalkos.dev/v1alpha1`, which every node of the cluster gets
    before its other documents. Cluster files have no such kind. There the same document stands
    in a MachineConfig or in a config file. A class's graph makes an Endpoint once its load
    balancer has an address.

What only a file system has { data-part="files-only" data-lit="standins f-import" }
:   `files` of a Cluster, a pool or a machine, `images.<name>.source.directory`, `secrets.file`
    and the `file` of a bootstrap client. The controller runs in a pod and reads none of them, so
    the API server refuses each with a CEL rule that is always false. `chalkctl cluster import`
    creates what stands in: a MachineConfig for each config file, a Secret with the secrets file,
    and a `kubernetes.io/tls` Secret for a bootstrap client. It refuses an image of a directory,
    which has to be pushed to a registry first.

ProvisionClass { data-part="obj-class" data-lit="obj-provision" }
:   How something is provisioned: the values a Provision may set, and a resource graph in KRO's
    format. A class is cluster-scoped, and a platform admin writes it. Its Go type is in the
    controller's own `pkg/api/v1alpha1`, because chalkctl provisions nothing and never reads it.

Provision { data-part="obj-provision" data-lit="obj-class obj-pool obj-machine obj-endpoint" }
:   A request to a class, for machines that join a pool or for a load balancer in front of a
    cluster. The controller renders the class's graph for it and applies the objects. Among them
    are Machines and Endpoints, which the other reconcilers treat as they treat hand-written
    ones. [Chapter 6](provisioning-machines.md) follows a Provision.

chalkctl { data-part="chalkctl" data-lit="f-load f-link-chalkctl sdk files-cluster files-pool files-machine files-config files-only commands" }
:   The executor on a workstation. `fleet.Load` reads the cluster files, a command plans one run,
    and chalkctl drives it to its end. By default the run's record is `runs/<cluster>.json`
    beside the secrets file, and the run lock is in the same directory. Its runs carry the
    executor's name `chalkctl/<user>@<host>`.

chalkos-controller { data-part="controller" data-lit="f-list f-link-controller sdk obj-cluster obj-pool obj-machine obj-config obj-operation obj-endpoint obj-class obj-provision" }
:   The executor in a Kubernetes cluster. `kube.List` reads the objects of one Cluster, and
    `fleet.Read` builds the cluster from their documents. A reconciler decides that a run is due
    and starts a job, which drives the run in a goroutine of its own. The record is the Cluster's
    `status.run`, the lock is a Lease, and the executor's name is `controller/<pod>`.
    [Chapter 3](runs-and-the-lease.md) covers the decision and the Lease.

The SDK { data-part="sdk" data-lit="f-link-chalkctl f-link-controller f-contract f-api chalkctl controller" }
:   The Go packages of chalkos that both executors link. `pkg/fleet` is the cluster model.
    `pkg/sdk/engine` plans and drives a run. `pkg/sdk/deliver` is the front end of a delivery and
    of an upgrade: it compares each node's config, runs the checks before a run and prepares each
    node's request. `pkg/sdk/rotation`, `pkg/sdk/operation` and `pkg/sdk/bringup` drive
    rotations, a flavor's operations and the bring-up. `pkg/client` connects to chalkd.

The image { data-part="image" data-lit="f-contract sdk obj-cluster files-cluster" }
:   The image that a Cluster's `images` name. Its contract is what the image accepts as config
    and declares about itself, with the flavor's hook table, orchestration descriptor and
    materials. chalkctl also reads it from the directory of an image build. The controller reads
    it from a registry alone, and pins each reference to a digest first.
    [How images are pinned](how-images-are-pinned.md) goes deeper.

The nodes { data-part="nodes" data-lit="f-api sdk" }
:   chalkd on each node. It sees no difference between the executors. Both reach it with a
    client certificate of the cluster CA, and both take a fencing token before they change
    anything. A node refuses a call whose token is older than the newest one it accepted.

</div>

## Read

These sections are the mechanism in full. Read them in this order.

1. The introduction of [Kinds](../kinds.md), up to its table of the eight kinds, 4 minutes. Look
   for which kinds have a status that the controller writes.
2. [One Cluster, built on its own](../clusters.md#one-cluster-built-on-its-own), 4 minutes. Look
   for what the controller leaves out of an object, and how a message names an object.
3. [Machines from a pool's inline machines](../clusters.md#machines-from-a-pools-inline-machines),
   3 minutes. Look for what happens to a Machine whose name a pool lists and does not own.
4. [What chalkctl refuses](https://chalkos.dev/reference/cluster-files/#what-chalkctl-refuses),
   3 minutes, on the chalkos site. Look for the two lists: what chalkctl refuses, and what the API
   server refuses.
5. [Asking for an Operation](../operations.md#asking-for-an-operation), 3 minutes. Look for the
   one kind of Operation that has no command.
6. The introduction of [Runs](../runs.md) and
   [Runs of another executor](../runs.md#runs-of-another-executor), 5 minutes. Look for how the
   controller tells its own run from one of chalkctl.
7. The introduction of [Provisioning](../provisioning.md), 3 minutes. Look for the two kinds
   that a class's graph emits for the controller itself.

## In the code

The manager's scheme registers one API group from two packages. chalkos brings the kinds that
chalkctl reads too, and the controller's package brings ProvisionClass and Provision:

```go title="cmd/chalkos-controller/main.go"
--8<-- "cmd/chalkos-controller/main.go:scheme"
```

Every job builds its cluster in the same four calls. `pinned` replaces each image reference by
the digest in the Cluster's status. `Build` makes the documents and passes them to `fleet.Read`.
The `nil` in `deliver.NewCluster` is the set of linked flavors:

```go title="pkg/controllers/env.go"
--8<-- "pkg/controllers/env.go:build"
```

The model and its two forms are mostly chalkos's code:

| Part | Where |
| --- | --- |
| The types of Cluster, MachinePool, Machine, MachineConfig, Operation and Endpoint | `pkg/fleet/v1alpha1` in chalkos |
| The types of ProvisionClass and Provision | `pkg/api/v1alpha1` |
| The CRDs, generated from both packages | `config/crd` |
| Objects to cluster documents, and cluster files to objects for an import | `pkg/fleet/kube` in chalkos |
| The cluster model, `fleet.Load` and `fleet.Read` | `pkg/fleet` in chalkos |
| A job's cluster, secrets store and connections to the nodes | `pkg/controllers/env.go` |
| The scheme, the flags and the set-up of the reconcilers | `cmd/chalkos-controller/main.go` |

The reconcilers of `pkg/controllers` each own one part of the objects. The table is the map of
the course:

| Reconciler | Owns | Chapter |
| --- | --- | --- |
| MachinePool, in `machinepool.go` | one Machine for each entry of a pool's `machines` | 1 |
| Machine, in `machine.go` | a Machine's status as read from its node, and the install of a node in maintenance mode | 2 |
| Cluster, in `cluster.go` | the pinned images, the secrets store, the members, each Machine's desired config and the decision to start a run | 3 and 4 |
| Operation, in `operation.go` | each Operation's phase and the decision to start its job | 5 |
| ProvisionClass and Provision, in `provisionclass.go` and `provision.go` | a compiled class, and the objects its graph renders for a Provision | 6 |

The reconcilers decide and write status. Three packages below them call the SDK: `pkg/node`
reads and installs a node, `pkg/runs` plans and drives a run, and `pkg/ops` runs an Operation.
`pkg/provision` holds every import of KRO.
[Chapter 7](sharing-a-cluster-with-chalkctl.md) returns to the two executors and hands one
cluster from one to the other.

## Check yourself

Answer each question before you open it.

??? question "An operator runs `kubectl apply -f chalkos.yaml` on cluster files. Their Cluster names nothing that only chalkctl reads, and their pool names `files: [workers.yaml]`. What does the namespace hold afterwards?"

    The Cluster, and no pool. kubectl sends one object at a time. The API server takes the
    Cluster and refuses the MachinePool at `spec.files`, so half a cluster is applied.
    `chalkctl cluster import` is the way in. It turns each config file into a MachineConfig and
    creates the Cluster paused. It unpauses the Cluster once the controller has found every node
    running what the objects give it. A cluster file that starts with the guard `%CHALKOS 1`
    stops kubectl before it sends anything.

??? question "A release of chalkos-k8s adds the operation `etcd-defrag` to its descriptor. What has to be released before an Operation with `run: {operation: k8s/etcd-defrag}` succeeds?"

    The flavor's image, and nothing of the controller. The controller looks the operation up in
    the descriptor that the cluster's images carry, which it reads from their contract in the
    registry. Until the Cluster's `images` name the new release, the Operation fails with
    `the images of cluster prod give the flavor k8s no operation etcd-defrag`. The controller's
    program holds no list of operations and no name of a flavor.

??? question "A pool created the Machine `node1` from its entry `machines.node1`. An admin changes `spec.address` in the Machine object. Which address does the next run connect to?"

    The address of the pool's entry. The MachinePool reconciler owns the Machine and sets its
    spec back to the entry. The cluster model would not have seen the edit in any case: the
    controller leaves a Machine that a pool owns out of the cluster documents, so the pool's
    entry alone declares the node. The change belongs in the pool.

??? question "Two Clusters share a namespace and the MachineConfig `common`. A pool of the first names an image that its Cluster does not define. Which of the two stops being ready?"

    Only the first. The controller builds each Cluster from its own objects, as chalkctl works on
    one cluster of its cluster files at a time. The first Cluster turns `Ready=False` with the
    reason `BuildFailed` and the model's message, which names the object as `MachinePool/<name>`
    where chalkctl would name a file. The second builds and runs as before.

## Homework

Each exercise stands alone and needs a checkout of chalkos-controller and Nix. None needs a
cluster. The second starts the API server of the test environment for a few seconds.

### Observe: what the program links

About 10 minutes. `go list -deps` prints every package that a program links. Write down, before
you run anything, whether the controller links the engine, a package of chalkctl and a package of
a flavor. Guess also whether it links more packages of chalkos or of its own. Then count:

```sh
nix develop -c go list -deps ./cmd/chalkos-controller | grep chalkos-dev/chalkos/pkg/sdk
nix develop -c go list -deps ./cmd/chalkos-controller | grep -c -e chalkctl -e chalkos-k8s -e chalkos-router
nix develop -c go list -deps ./cmd/chalkos-controller | grep -c chalkos-dev/chalkos/
nix develop -c go list -deps ./cmd/chalkos-controller | grep -c chalkos-dev/chalkos-controller/
```

??? success "What the program links"

    ```text
    github.com/chalkos-dev/chalkos/pkg/sdk/flavor
    github.com/chalkos-dev/chalkos/pkg/sdk
    github.com/chalkos-dev/chalkos/pkg/sdk/engine
    github.com/chalkos-dev/chalkos/pkg/sdk/materials
    github.com/chalkos-dev/chalkos/pkg/sdk/secretsource
    github.com/chalkos-dev/chalkos/pkg/sdk/deliver
    github.com/chalkos-dev/chalkos/pkg/sdk/hookcall
    github.com/chalkos-dev/chalkos/pkg/sdk/operation
    github.com/chalkos-dev/chalkos/pkg/sdk/phase
    github.com/chalkos-dev/chalkos/pkg/sdk/runsetup
    github.com/chalkos-dev/chalkos/pkg/sdk/revocation
    github.com/chalkos-dev/chalkos/pkg/sdk/rotation
    github.com/chalkos-dev/chalkos/pkg/sdk/rotate
    github.com/chalkos-dev/chalkos/pkg/sdk/bringup
    github.com/chalkos-dev/chalkos/pkg/sdk/engine/kube
    github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube
    0
    69
    8
    ```

    The engine, the front ends and the drivers of rotations, operations and the bring-up are all
    chalkos's. The two packages that end in `kube` are the controller's side of the table above:
    the run's record and the Lease in `engine/kube`, and the secrets store in
    `secretsource/kube`. No package of chalkctl and none of a flavor is linked. The program is 69
    packages of chalkos and 8 of its own, `main` included.

### Read: from objects to a cluster

About 15 minutes. The conversion is chalkos's code, which the Go module cache holds. Print its
directory, and open `pkg/fleet/kube/kube.go` and `pkg/fleet/load.go` below it:

```sh
nix develop -c go list -m -f '{{.Dir}}' github.com/chalkos-dev/chalkos
```

Start at `loadCluster` in `pkg/controllers/env.go` and answer:

1. Which function turns one object into a cluster document, and which fields does it drop?
2. `List` reads every MachineConfig of the namespace. Which of them reach the cluster?
3. `fleet.Read` refuses three things that `fleet.Load` accepts. Which, and why can an object
   never hold them?

Then run the two tests that hold both ends in place. The first is chalkos's and runs from this
checkout, because the package is a dependency. The second applies each field that only chalkctl
reads to a real API server:

```sh
nix develop -c go test github.com/chalkos-dev/chalkos/pkg/fleet/kube -run 'TestDocuments$' -v
nix develop -c go test ./test/crd -run TestCELRefusals -v
```

??? success "Answers"

    1. `document` in `kube.go`. It marshals the object's spec into a document of the same kind
       and name, parses it as chalkctl parses a file, and deletes `paused` and `fingerprint`,
       the `controllerFields`.
    2. Only the ones that the Cluster, its pools or their machines name in `configs`.
       `Documents` skips the others, which may belong to another Cluster of the namespace.
    3. Config files in `files`, an image's `directory` and `secrets.file`, in `filesOnly`. The
       API server refuses each of these fields before an object exists, so `fleet.Read` refuses
       them only as a second line.

    ```text
    === RUN   TestDocuments
    --- PASS: TestDocuments (0.00s)
    PASS
    ok  	github.com/chalkos-dev/chalkos/pkg/fleet/kube	0.009s
    ```

    ```text
    === RUN   TestCELRefusals
    === RUN   TestCELRefusals/files_of_a_cluster
    === RUN   TestCELRefusals/files_of_a_pool
    === RUN   TestCELRefusals/files_of_a_pool's_machine
    === RUN   TestCELRefusals/files_of_a_Machine
    === RUN   TestCELRefusals/an_image_directory
    === RUN   TestCELRefusals/an_image_without_a_source
    === RUN   TestCELRefusals/a_secrets_file
    === RUN   TestCELRefusals/a_bootstrap_client_file
    === RUN   TestCELRefusals/a_MachineConfig_without_documents
    --- PASS: TestCELRefusals (2.02s)
        --- PASS: TestCELRefusals/files_of_a_cluster (2.01s)
        --- PASS: TestCELRefusals/files_of_a_pool (0.00s)
        --- PASS: TestCELRefusals/files_of_a_pool's_machine (0.00s)
        --- PASS: TestCELRefusals/files_of_a_Machine (0.00s)
        --- PASS: TestCELRefusals/an_image_directory (0.00s)
        --- PASS: TestCELRefusals/an_image_without_a_source (0.00s)
        --- PASS: TestCELRefusals/a_secrets_file (0.00s)
        --- PASS: TestCELRefusals/a_bootstrap_client_file (0.00s)
        --- PASS: TestCELRefusals/a_MachineConfig_without_documents (0.00s)
    PASS
    ok  	github.com/chalkos-dev/chalkos-controller/test/crd	4.521s
    ```

    Seven of the nine cases are fields that only chalkctl reads. `TestDocuments` expects a
    Cluster document without `paused`, and no document for the Machine that its pool owns.

### Change: turn the example's objects into cluster files

About 15 minutes. `examples/kubevirt/cluster/cluster.yaml` holds the objects of a whole cluster.
The exercise feeds a copy of it to chalkctl's reader and removes what the reader refuses, one
refusal at a time. Predict how many kinds of change the copy needs before the reader takes it.

Save this program as `/tmp/twin/main.go`. It calls `fleet.Load`, as chalkctl does:

```go
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/chalkos-dev/chalkos/pkg/fleet"
)

func main() {
	docs, err := fleet.Load(context.Background(), os.Args[1], fleet.Options{})
	if err != nil {
		fmt.Println("refused:", err)
		return
	}
	for _, name := range docs.ClusterNames() {
		c, _ := docs.Cluster(name)
		fmt.Println("cluster", name, "with the nodes", c.NodeNames())
	}
}
```

Copy the example and run the program from the repository's root, so that it uses the chalkos of
`go.mod`. Edit `/tmp/twin/prod.yaml` after each refusal and run it again:

```sh
cp examples/kubevirt/cluster/cluster.yaml /tmp/twin/prod.yaml
nix develop -c go run /tmp/twin/main.go /tmp/twin/prod.yaml
```

??? success "What the reader refuses"

    Three kinds of change. The reader refuses the copy three times and then takes it:

    ```text
    refused: /tmp/twin/prod.yaml: Namespace "prod" of v1 is a config document; reference it from files
    refused: /tmp/twin/prod.yaml: MachineConfig "cluster": - at '/metadata': additional properties 'namespace' not allowed
    refused: /tmp/twin/prod.yaml: Provision "prod-api" is read by the chalkos controller; chalkctl reads Cluster, MachinePool, Machine and MachineConfig documents
    cluster prod with the nodes []
    ```

    1. The Namespace is no cluster document. Delete it.
    2. A cluster document's metadata holds a name and nothing else. Delete `namespace: prod`
       from every document.
    3. Provision is a kind of the controller alone. Delete the three Provisions.

    The Cluster, the two MachinePools and the three MachineConfigs pass unchanged, field for
    field. The cluster has no nodes, because the example's Machines come from its Provisions: an
    operator who runs this cluster with chalkctl lists the machines in the pools.

## Next

[Chapter 2](reading-installing-and-trusting-nodes.md) takes one Machine and follows the Machine
reconciler: what it reads from the node, how it installs a node that waits in maintenance mode,
and how the cluster's trust reaches the node.

To go deeper from here:

- [Changing the API](changing-the-api.md) is the deep dive on what a new field passes through,
  from the Go type in chalkos to the CRD and the cluster files.
- [Cluster files](https://chalkos.dev/reference/cluster-files/) is the reference of the left
  column of the figure, on the chalkos site.
