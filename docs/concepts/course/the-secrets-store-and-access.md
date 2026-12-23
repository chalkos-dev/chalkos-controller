---
title: "The secrets store and access"
description: "Chapter 4 of the course: the Secret that holds a cluster's keys, the other Secrets around a cluster, and who can read or use each"
---

# The secrets store and access

Chapter 4 of [the course](../index.md#the-course). It takes about 40 minutes: 15 for this page
and 25 for its readings. The homework is optional.

## The problem

chalkctl keeps a cluster's secrets in one file on an operator's machine: the cluster CA with its
key, the node issuer, the recovery secret, the signed lists and the materials of the cluster's
images. An operator keeps the file encrypted and decrypts it for one command.
[The node API](https://chalkos.dev/how-it-works/course/the-node-api/), a chapter of the chalkos
course, shows what the key is worth: whoever holds it issues an admin certificate that every node
of the cluster accepts.

The controller needs that key far more often than an operator does. It reads every node every two
minutes, and each read presents an admin certificate. An install issues the node's certificate. A
run delivers each node's materials. The controller is a pod, without a passphrase and without a
person at a keyboard, so the file has to lie where a pod reads it.

That place is a Kubernetes Secret, and the file in it is not encrypted. Access to a cluster then
becomes a matter of Kubernetes: who can read that Secret, what the controller's own account
reaches, and what a user can have the controller do without reading any key. This chapter follows
each Secret around a cluster to its readers.

## The picture

Six ideas carry the chapter.

- The store is chalkctl's secrets file, in the same format, under the key `secrets.json` of one
  Secret for each cluster. The Cluster names the Secret in `spec.secrets.secretRef`. Without that
  field the controller creates `<cluster>-secrets` with a new cluster CA, as `chalkctl gen secrets`
  does.
- The controller reads Secrets one at a time and by name. Every read is a `get` past the client's
  cache, so its ClusterRole grants `get`, `create` and `update` on Secrets and neither `list` nor
  `watch`. The price is that a changed Secret starts no reconcile.
- A write to the store is guarded twice. The Secret's `resourceVersion` makes the API server
  refuse a write over another writer's. The controller also reads the Cluster again right before
  it writes, so a cluster that was paused meanwhile keeps its store as it is.
- No key leaves the store as it is. The controller issues from it: an admin certificate for
  itself that lives one hour, a node's certificate at its install, and each node's share of the
  materials. The Cluster's `status.trust` shows what the store records, with nothing secret in it.
- Three other kinds of Secret stand beside the store: the values that `Secret` documents name as
  sources, the bootstrap clients of an image builder's Bootstrap CA, and the outputs of
  Operations. A source cannot name a store or a bootstrap client.
- A user changes a cluster without any key, by creating an Operation. An admission policy decides
  which kinds of Operation a user may create, so the right to ask for a kubeconfig is not the
  right to rotate the cluster CA.

Choose a part to read what it is and what it reaches. The example is the cluster `site` in the
namespace `chalkos`. An arrow points the way a value travels, and the word on it is the verb that
RBAC must grant on Secrets.

<figure class="course-figure" id="fig-secrets">
--8<-- "docs/concepts/course/figures/secrets-readers.svg"
<figcaption>The Secrets of a cluster's namespace, the people and the controller that read or write them, and what the controller gives out below.</figcaption>
</figure>

<div class="course-explore" data-figure="fig-secrets" markdown>

Secrets store { data-part="store" data-lit="f-store f-admin-store controller admin" }
:   The cluster's secrets file as plaintext JSON, under the key `secrets.json`. It holds the
    cluster CA and the node issuer with their keys, the recovery secret, the signed lists of
    revoked and retired names, and the materials the cluster's images declare, such as the
    Kubernetes CAs of a chalkos-k8s image. A store that the controller creates is named
    `site-secrets`. It has the type `fleet.chalkos.dev/secrets` and the label
    `fleet.chalkos.dev/cluster: site`, and it has no owner, so deleting the Cluster keeps it. The
    file's `storeVersion` moves on with every write. An install that was prepared from an older
    version is not sent.

The controller { data-part="controller" data-lit="f-store f-values f-bootstrap f-output store values bootstrap output" }
:   A pod that runs as the ServiceAccount `chalkos-controller`. Its ClusterRole grants `get`,
    `create` and `update` on Secrets. It reads each Secret by name through the manager's API
    reader, which bypasses the cache, and it never lists or watches Secrets. From the store it
    issues itself an admin certificate with the name `chalkos-controller`, which lives one hour.
    A reconcile of a Machine issues one and drops it, and a run issues a new one after half an
    hour. `install.yaml` and the Helm chart bind the role with a ClusterRoleBinding, so its `get`
    reaches a Secret of any namespace whose name it knows.

Administrator { data-part="admin" data-lit="f-admin-store f-admin-values store values" }
:   Whoever has `get` on the store holds the cluster CA's key, and so administers every node of
    the cluster. The store has no finer right inside it. kubectl prints the file, chalkctl takes
    it with `--secrets`, and `chalkctl cluster export` reads the objects and the store with the
    credentials of a kubeconfig. The administrator also writes the Secrets that documents name as
    sources. [Chapter 7](sharing-a-cluster-with-chalkctl.md) covers work on one cluster with both
    tools.

Values of Secret documents { data-part="values" data-lit="f-values f-admin-values controller admin" }
:   A `Secret` document of a MachineConfig takes a value from
    `sources: {password: kubernetes://site-bgp/password}`: the key `password` of the Secret
    `site-bgp` in the cluster's namespace. The controller reads the Secret once each time it
    builds the nodes' config, and the value reaches the node inside its config. The controller
    watches no Secret, so a changed value arrives with the cluster's next reconcile. A source that
    names a store or a bootstrap client is refused before the Secret is read. Otherwise a
    MachineConfig could deliver a cluster's keys to a node as config.

Image builder { data-part="builder" data-lit="f-builder bootstrap" }
:   The owner of an image's Bootstrap CA, whose key stays with the image's build and never reaches
    the cluster. `chalkbuild bootstrap-ca client` issues a client certificate of that CA, which
    lives a year by default. The builder stores it as a `kubernetes.io/tls` Secret in the
    cluster's namespace.

Bootstrap client { data-part="bootstrap" data-lit="f-bootstrap f-builder controller builder node f-node" }
:   A node in maintenance mode whose image carries a Bootstrap CA accepts an installer only with
    a certificate of that CA. The Cluster lists the Secrets in `spec.bootstrapClients`. Before
    each install the controller reads them and offers their certificates in the order of the list,
    with its admin certificate last. The node gets the first one that one of its Bootstrap CAs
    issued. A Secret that is missing, holds no key pair or has expired turns the Machine `Failed`,
    and the controller does not try the install. It reads the Secrets again every
    `--observe-interval`.

User { data-part="user" data-lit="f-operation f-user policy output" }
:   Someone who needs a result and no key. Alice creates an Operation that runs `k8s/kubeconfig`
    with an output `kubeconfig: {secret: {name: alice-kubeconfig}}`. She needs `create` on
    `operations`, `create` on the virtual subresource `operations/k8s.kubeconfig`, and `get` on
    the Secret that the Operation writes. She needs no right on the store: the controller acts
    with its own.

Admission policy { data-part="policy" data-lit="f-operation user" }
:   RBAC alone grants `create` on `operations` for every kind of Operation. The
    ValidatingAdmissionPolicy `operations.fleet.chalkos.dev` works out the kind from the spec,
    such as `core.rotate` or `k8s.kubeconfig`, and asks the API server's authorizer whether the
    user may `create` the subresource `operations/<kind>`. It checks every create and every update
    that changes the spec. It checks the controller too, whose role names `core.remove`,
    `core.retire` and `core.disrupt` for the Operations it creates itself.

Output of an Operation { data-part="output" data-lit="f-output f-user controller user" }
:   A Secret of the type `fleet.chalkos.dev/operation-output` that holds an output under its
    name. The Operation owns it, so deleting the Operation deletes it. The controller writes into
    no Secret of that name that the Operation does not own. An output of the type `credential`,
    such as a kubeconfig, goes to a Secret alone and never into the Operation's status.

Node { data-part="node" data-lit="f-node controller store" }
:   A node reads no Secret. The controller sends it what it holds, over the node API. At the
    install that is the node's certificate and key, issued by the node issuer, the trust with the
    certificates of the cluster's CAs and the signed lists, and the recovery key of a node whose
    storage falls back to one. With its config the node gets its share of the materials. The
    cluster CA's key never reaches a node.

A class's objects { data-part="class" data-lit="f-class controller" }
:   The graph of a ProvisionClass receives three things from the controller: the Cluster's name,
    the pool's name and the names of the members. It receives nothing of the store. The rights
    for the kinds a class names reach the controller through ClusterRoles with the label
    `fleet.chalkos.dev/aggregate-to-controller: "true"`, and they hold in every namespace.
    [Chapter 6](provisioning-machines.md) covers classes.

status.trust { data-part="trust" data-lit="f-trust store controller" }
:   What the store records, without a key: the trust generation, the fingerprints of the cluster
    CAs, the revoked and retired names, a rotation in progress and the expiries of the CAs. The
    controller writes it each time it reads the store. Whoever may read the Cluster reads it, and
    `kubectl get cluster -o wide` shows the generation in the column `TRUST`.

</div>

Two rights in this figure are wider than they look. The controller's `get` holds in every
namespace its binding reaches, and a rule's `resourceNames` cannot narrow it to the stores. A
RoleBinding in each namespace of a cluster, in place of the ClusterRoleBinding, confines it. A
user who may change a MachineConfig of a cluster can have the controller read any Secret of that
namespace, other than a store or a bootstrap client, and deliver its value to a node as config.

## Read

These sections are the mechanism in full. Read them in this order.

1. [The secrets store](../clusters.md#the-secrets-store) and
   [How the store is kept in step](../clusters.md#how-the-store-is-kept-in-step), 5 minutes. Look
   for the two things a sync does, and for the one it never does.
2. [Bringing a chalkctl secrets file](../clusters.md#bringing-a-chalkctl-secrets-file) and
   [Deleting a Cluster](../clusters.md#deleting-a-cluster), 2 minutes. Look for why the store has
   no owner.
3. [The trust status](../clusters.md#the-trust-status), 3 minutes. Look for the field that tells
   whether the store is behind a node.
4. [Secret values from Kubernetes Secrets](../clusters.md#secret-values-from-kubernetes-secrets),
   2 minutes. Look for when a changed value reaches a node's desired config.
5. [Bootstrap clients](../bootstrap-clients.md), 5 minutes. Look for what a node in maintenance
   mode cannot check, and what that means for a client that leaks.
6. [Access](../access.md), 5 minutes. Look for why `resourceNames` cannot confine the controller,
   and for the subresources that no API server serves.
7. [Flavor operations](../operations.md#flavor-operations), 3 minutes. Look for who may read an
   output, and who grants that.

## In the code

The code that reads and writes the store is in chalkos, in `pkg/sdk/secretsource/kube`, because
chalkctl creates and reads the same Secret when it hands a cluster over or takes it back. The
controller decides when to write. Right before it creates or changes a store, it reads the
Cluster once more:

```go title="pkg/controllers/secrets.go"
--8<-- "pkg/controllers/secrets.go:unchanged"
```

An install offers the cluster's bootstrap clients and the admin certificate in one list. chalkos
picks from it: the first certificate that a CA the node names has issued, and else the last.

```go title="pkg/node/install.go"
--8<-- "pkg/node/install.go:offered"
```

The admission policy is two CEL expressions. The first names the kind, and the second asks the
authorizer for the subresource of that name:

```yaml title="config/policy/operations.yaml"
--8<-- "config/policy/operations.yaml:kind"
```

The controller's ClusterRole is generated from the `+kubebuilder:rbac` markers above each
reconciler, so each one states the verbs on Secrets that it needs:

| Reconciler | Verbs on Secrets | Needs them to |
| --- | --- | --- |
| Cluster, in `cluster.go` | `get`, `create`, `update` | create the store, sync it and resolve sources |
| Machine, in `machine.go` | `get` | read the store, the bootstrap clients and the sources |
| Runner, in `run.go` | `get`, `update` | record in the store what a run changes, such as a bootstrap |
| Operation, in `operation.go` | `get`, `create`, `update` | write a rotation into the store, and create output Secrets |

The parts of the mechanism and their files:

| Part | File |
| --- | --- |
| The sync of the store, its condition and its events | `pkg/controllers/secrets.go` |
| The Secret's name, type and key, its versions, and the `kubernetes://` sources | `pkg/sdk/secretsource/kube` in chalkos |
| The format of the secrets file and what a sync changes | `pkg/clustersecrets` in chalkos |
| The writes of runs, Operations and rotations | `pkg/controllers/env.go` |
| The admin certificate of a reconcile and of a run | `pkg/controllers/machine.go`, `pkg/controllers/run.go` |
| The bootstrap clients | `pkg/controllers/bootstrap.go`, `pkg/node/install.go` |
| Secret values kept out of statuses, events and logs | `Scrub` in `pkg/node/install.go` |
| Output Secrets | `writeSecret` in `pkg/controllers/operation.go` |
| The controller's rights | `config/rbac/role.yaml`, generated from the markers |
| The admission policy | `config/policy/operations.yaml` |
| The tests of the store and of the policy | `pkg/controllers/secrets_test.go`, `pkg/controllers/operation_api_test.go` |

## Check yourself

Answer each question before you open it.

??? question "An administrator deletes the Cluster `site`, which had no `spec.secrets`, and applies it again. Which cluster CA does the new Cluster use, and what if the Secret `site-secrets` was deleted too?"

    The old one. The controller created `site-secrets` without an owner, so deleting the Cluster
    kept it. The new Cluster looks for a Secret of that name, finds one with the type
    `fleet.chalkos.dev/secrets` and the label of the cluster `site`, and takes it as its store.
    The installed nodes stay reachable. With the Secret deleted, the controller creates a store
    with a new cluster CA. Every installed node then refuses the controller's admin certificate,
    because it trusts the old CA alone.

??? question "The password in the Secret `site-bgp` changes. No object of the cluster changes. When does a router's desired config change, and what makes it change sooner?"

    At the cluster's next reconcile. A Cluster that names images is reconciled again every
    `--observe-interval`, two minutes by default. The controller reads the Secret with a single
    `get` when it builds the nodes' config, and it watches no Secret, so the change starts
    nothing. A change to one of the cluster's objects, such as a MachineConfig, reconciles the
    cluster at once.

??? question "Carol's Role grants `create` and `patch` on `operations` and `create` on `operations/core.rotate`. Dave's Role grants `patch` on `operations` alone. Carol creates a rotation of the cluster CA. Can Dave set its `finishNow`?"

    No. The policy checks every create and every update that changes the spec, and `finishNow`
    is part of the spec. The API server asks its authorizer whether Dave may `create`
    `operations/core.rotate`, and refuses the update. An update of the status never reaches the
    policy, because it goes through the status subresource.

??? question "A store is restored from last week's backup. Since then a revocation changed the cluster's lists. What does the controller report, and on which objects?"

    Each Machine whose node holds a newer trust generation than the store turns `Ready=False`
    with the reason `SecretsBehind`. A node reports its generation with its status, and the
    controller compares it with the `trustGeneration` of the store at every read. The store has
    no way to say that it is an old copy. The nodes say it.

??? question "A bootstrap client leaks. The image builder issues a new one and replaces the Secret `prod-installer`. Does that stop the leaked one?"

    No. A node in maintenance mode holds no list of revoked certificates, so it accepts the
    leaked client until the certificate expires. Only an image with another Bootstrap CA refuses
    it. The replaced Secret changes what the controller presents, and nothing about what a node
    accepts.

## Homework

Each exercise stands alone and needs a checkout of chalkos-controller and Nix. None needs a
cluster. The third runs against the API server of the test environment.

### Observe: the file inside a new store

About 10 minutes. It needs `jq`. For a Cluster without `spec.secrets` the controller generates
the secrets of a new cluster with the function that `chalkctl gen secrets` calls. chalkos is a
dependency of the controller, so the checkout runs chalkctl at the pinned release.

Write down first which top-level keys you expect in the file, and which of them hold a private
key. Then generate a file and look:

```sh
mkdir /tmp/store
nix develop -c go run github.com/chalkos-dev/chalkos/cmd/chalkctl gen secrets \
  --cluster lab --plaintext --out /tmp/store
jq -c keys /tmp/store/lab.json
jq -c '{cluster, storeVersion, trustGeneration}' /tmp/store/lab.json
jq -c '.ca.current | map_values(.[0:27])' /tmp/store/lab.json
jq -c keys /tmp/store/lab.pub.json
```

??? success "What the file holds"

    ```text
    ["ca","cluster","nodeIssuer","recoverySecret","retired","revocations","storeVersion","trustGeneration","version"]
    {"cluster":"lab","storeVersion":1,"trustGeneration":1}
    {"certificate":"-----BEGIN CERTIFICATE-----","key":"-----BEGIN PRIVATE KEY-----"}
    ["ca","cluster","nodeIssuer","version"]
    ```

    `ca` and `nodeIssuer` each hold a certificate and its private key, and `recoverySecret` is
    the secret that every node's recovery key is derived from. The two lists are signed and
    empty. The file names its cluster, so a store of another cluster is refused. It has no
    `materials`, because the command read no image. The controller adds the materials that an
    image declares when it creates the store, or at a later sync when it could not read the
    image then. Its store is this file under the key `secrets.json`.

    `lab.pub.json` is the half without keys. The controller keeps no such file. The Cluster's
    `status.trust` takes its place. Delete `/tmp/store` when you are done.

### Read: the write of a store

About 15 minutes. Open `pkg/controllers/secrets.go` and read the function `secrets`. Then open
`store.go` in the directory that this command prints:

```sh
nix develop -c go list -f '{{.Dir}}' github.com/chalkos-dev/chalkos/pkg/sdk/secretsource/kube
```

Answer from the code:

1. In which cases does `secrets` return before it creates or changes a store, although the store
   is missing or lacks a material?
2. `Save` fails when the Secret changed since it was read. What does the reconciler do then?
3. Which event tells an operator what a sync changed, and what does its message leave out?
4. A Secret named `site-secrets` exists and holds a valid secrets file of the cluster `site`.
   When does the controller still refuse it?

??? success "Answers"

    1. The Cluster names a Secret that does not exist: the controller creates none for it, and
       `SecretsReady` is `False` with the reason `SecretNotFound`. The store is missing and the
       cluster is paused, or its objects do not build. The Secret holds no secrets file of this
       cluster, with the reason `SecretsInvalid`. The store exists and the cluster is paused, or
       its objects do not build: the controller reads it for `status.trust` and writes nothing.
       The images of the cluster's pools do not declare the same materials, or the sync fails, with
       the reason `SyncFailed`.
    2. `Save` sends the Secret with the `resourceVersion` it was read at, so the API server
       answers with a conflict. `secrets` returns `errRetry`, and the reconciler comes back
       after `--retry-interval` and reads the Cluster and the store again. Nothing is merged by
       hand. The other writer's change, such as a rotation's phase, stays.
    3. `SecretsSynced`, with the name of each material and what happened to it, such as
       `clusterToken generated, joinKey orphaned`. `summary` builds the message from names alone,
       so no value reaches an event.
    4. When the Cluster has no `spec.secrets.secretRef` and the Secret lacks the type
       `fleet.chalkos.dev/secrets` or the label `fleet.chalkos.dev/cluster: site`. `LoadStore`
       takes a managed store only if the controller or `chalkctl cluster import` created it for
       this cluster. A Secret of any type passes once the Cluster names it in
       `spec.secrets.secretRef`.

### Change: prove that a source cannot name a store

About 20 minutes. `TestSecretSourcesThatDoNotResolve` in `pkg/controllers/controllers_test.go`
gives three machines a source that does not resolve, and compares the message of each Machine's
`UpToDate` condition. Its Cluster is named `c`, so the controller creates the store `c-secrets`.

Add a fourth machine `n4` whose MachineConfig names `kubernetes://c-secrets/secrets.json`.
Predict the message, add it to the expected messages, and run the test:

```sh
nix develop -c go test ./pkg/controllers -run TestSecretSourcesThatDoNotResolve
```

A wrong prediction fails after about 30 seconds and prints the message the Machine has.

??? success "The three lines, and what the controller says"

    ```go
    machineConfig("store", sourceDoc("s", "kubernetes://c-secrets/secrets.json")),
    ```

    ```go
    "n4": {Configs: ref("store")},
    ```

    ```go
    "n4": `MachineConfig/store: Secret "s": resolve key "k": the Secret ` + ns + `/c-secrets is the secrets store of the Cluster c: a kubernetes:// source names no Secret that holds a cluster's keys`,
    ```

    With them the test passes:

    ```text
    ok  	github.com/chalkos-dev/chalkos-controller/pkg/controllers	4.573s
    ```

    The resolver lists the Clusters of the namespace before its first read. It refuses the store
    and the bootstrap clients of each by their names, without a `get`. A second check, on the
    type `fleet.chalkos.dev/secrets`, catches a store that no Cluster names any more. The node
    `n4` gets no config from the controller: its desired version stays empty, and its `UpToDate`
    condition is `Unknown` with the reason `SecretSources`.

## Next

[Chapter 5](operations-and-maintenance-jobs.md) changes what this chapter kept still: an
Operation rotates a key of the store or revokes a name, and the maintenance jobs renew what
expires.

To go deeper from here:

- [Rotation and revocation](https://chalkos.dev/how-it-works/course/rotation-and-revocation/), a
  deep dive of the chalkos course, explains the lists and the trust generation that the store
  records.
- [Manage secrets](https://chalkos.dev/operate/secrets/) on the chalkos site describes the
  secrets file as chalkctl keeps it.
- [Conditions](../../reference/conditions.md#secretsready) lists every reason of `SecretsReady`.
