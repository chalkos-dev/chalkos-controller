---
title: "How the controller keeps secrets and reaches nodes"
description: "Where the chalkos controller keeps a fleet's secrets, how it keeps the store in step with the fleet, and what it reads from installed nodes into their Machines"
---

# How the controller keeps secrets and reaches nodes

The controller reaches nodes with the fleet's secrets, as chalkctl does with its secrets file. This
page describes where the controller keeps them and what it reads from installed nodes. It does not
install nodes yet.

## The secrets store

A fleet's secrets are what chalkctl keeps in its secrets file: the OS CA, the recovery secret,
each cluster's node CA and the materials its images declare. The controller keeps the same file,
unencrypted, in a Kubernetes Secret of the fleet's namespace under the key `secrets.json`. That
Secret is the fleet's secrets store.

`spec.secrets.secretRef` names the Secret. Without `spec.secrets`, the controller creates one
named `<fleet>-secrets` with a new OS CA, as `chalkctl gen secrets` does for a new fleet. The
Secret has the type `fleet.chalkos.dev/secrets` and the label `fleet.chalkos.dev/fleet: <fleet>`:

```text
$ kubectl get secret -n fleet-site -l fleet.chalkos.dev/fleet=site
NAME           TYPE                        DATA   AGE
site-secrets   fleet.chalkos.dev/secrets   1      2m
$ kubectl get fleet site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
the secrets store site-secrets holds every cluster of the fleet and the materials their images declare
```

### Keeping the store in step

The controller keeps the store in step with the fleet, as `chalkctl secrets sync` does, each time
it reconciles the Fleet:

- It adds each cluster the store lacks, with a node CA of its own.
- It generates every material a cluster's images declare that the store lacks.
- It marks orphaned a material that no image of its cluster declares any more, and keeps it.

It never replaces or removes a value, and it keeps a cluster that left the fleet. To remove
orphaned materials, run `chalkctl secrets prune` against the file.

Each write moves the file's `storeVersion` on. A write fails when the Secret changed since the
controller read it; the controller then reads the Secret again and retries. Right before a write
it reads the Fleet again too, and writes nothing when the Fleet was paused or changed meanwhile. A Fleet event records
each write with the names of the materials it changed, never their values:

```text
$ kubectl events -n fleet-site --for fleet/site
LAST SEEN   TYPE     REASON           OBJECT       MESSAGE
2m          Normal   SecretsCreated   Fleet/site   created the secrets store site-secrets with a new OS CA and the clusters edge
5s          Normal   SecretsSynced    Fleet/site   synced the secrets store site-secrets: core/nodeCA generated, core/clusterToken generated, edge/joinKey orphaned
```

To read what an image declares, the controller reads the image from its registry. When it cannot,
it still adds the cluster with its node CA, and reads the image again every `--retry-interval`
(30 seconds by default).

### A fleet that chalkctl runs

A fleet that chalkctl already runs keeps its secrets file. Put the decrypted file into a Secret and
name it in `spec.secrets.secretRef`:

```sh
age -d -i key.txt secrets.age > secrets.json
kubectl create secret generic site-secrets -n fleet-site --from-file=secrets.json
shred -u secrets.json
```

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Fleet
metadata: {name: site, namespace: fleet-site}
spec:
  secrets:
    secretRef: {name: site-secrets}
```

A Secret you name can have any type. The controller reads and writes the key `secrets.json` alone
and leaves the Secret's other keys as they are.

### Who can read the store

The store holds the OS CA's key. Whoever can read the Secret can install and administer every node
of the fleet, so grant `get` on it to the controller and the fleet's administrators alone. The
controller reads it with one `get` per reconcile. It neither lists, watches nor caches Secrets, and
never writes a value from the store into a status, an event or a log.

The controller's ClusterRole in `config/rbac/` grants `get`, `create` and `update` on Secrets.
Bound with a ClusterRoleBinding, that holds in every namespace: a rule's `resourceNames` cannot
name `<fleet>-secrets` for every fleet, and `create` takes no resource name at all. To confine
the controller to the namespaces of its fleets, bind the ClusterRole with a RoleBinding in each
of them instead:

```sh
kubectl create rolebinding chalkos-controller -n fleet-site \
  --clusterrole=chalkos-controller --serviceaccount=<namespace>:<service account>
```

The controller still lists and watches the fleet kinds in every namespace. For that, copy those
rules into a ClusterRole of their own and bind it with a ClusterRoleBinding.

The controller takes no Secret named `<fleet>-secrets` that it did not create: one without the
type `fleet.chalkos.dev/secrets` and the label `fleet.chalkos.dev/fleet: <fleet>` turns
`SecretsReady` to `False` with reason `SecretsInvalid`, and the controller leaves it as it is.
To use such a Secret as the store, name it in `spec.secrets.secretRef`.

### Deleting a Fleet

Deleting a Fleet keeps its store: the controller creates `<fleet>-secrets` without an owner. Every
installed node trusts the OS CA in it, and a new store would leave them unreachable. Delete the
Secret yourself once the fleet's nodes are gone.

### Pausing a fleet

A paused fleet's store is read and never changed. A paused fleet without a store gets none until
it is unpaused.

### The SecretsReady condition

The Fleet's `SecretsReady` condition gives the store's state:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Synced` | The store holds every cluster and the materials their images declare. |
| `True` | `Paused` | The fleet is paused. The controller reads the store and does not change it. |
| `False` | `ImagesUnread` | An image of a cluster cannot be read, so the store lacks what it declares. The cluster and its node CA are there. The message names the image and the error. |
| `False` | `SecretNotFound` | The Secret `spec.secrets.secretRef` names does not exist. |
| `False` | `SecretsInvalid` | The Secret has no key `secrets.json` or holds a file this chalkos does not read, or a `<fleet>-secrets` exists that the controller did not create. |
| `False` | `SyncFailed` | The images declare what the store cannot take, such as two pools of one cluster whose images declare different materials, a material whose type changed, or a cluster the store holds with another flavor. |
| `False` | `Paused` | The fleet is paused and has no store, so the controller creates none. |
| `Unknown` | `BuildFailed` | The namespace's objects build no fleet. |

The controller tries again every `--retry-interval` after `ImagesUnread`, `SecretNotFound` and
`SecretsInvalid`, so a Secret created later or a registry back up is picked up without another
change. A change to the fleet's objects fixes `SyncFailed`.

```text
$ kubectl get fleet site -n fleet-site -o jsonpath='{.status.conditions[?(@.type=="SecretsReady")].message}'
Cluster edge: the image k8s-metal cannot be read: GET https://registry.site.local/v2/chalkos/k8s-metal/manifests/v1: …
```

## What the controller reads from installed nodes

For each Machine with an address, the controller dials chalkd with an admin certificate it issues
from the store's OS CA. The certificate lives for an hour and stays in the controller's memory.
The controller verifies the node's certificate with the OS CA and the cluster's node CA, for the
Machine's name, as `chalkctl status` does. It then reads the node's status into the Machine:

```yaml
status:
  phase: Running
  os:
    rootHash: 3b0c51e2…          # the image the node runs
    stagedRootHash: 8e41a0c7…    # the image it boots next, while an upgrade is staged
    certificateNotAfter: "2027-12-07T10:00:00Z"
    trustGeneration: 7
  config: {running: d2935c0e…, staged: d2935c0e…, desired: d2935c0e…}
  conditions:
    - {type: AddressKnown, status: "True", reason: Address}
    - {type: Installed, status: "True", reason: Installed}
    - {type: Ready, status: "True", reason: Reachable}
    - {type: UpToDate, status: "True", reason: UpToDate}
```

Nodes do not push. The controller reads every installed node again each `--observe-interval`
(2 minutes by default). `--node-call-timeout` (10 seconds) bounds one read, and
`--machine-concurrency` (4) is how many Machines the controller works on at once.

A node that does not answer is tried again after `--retry-interval` (30 seconds by default), then
after as long as it has been unreachable, so the wait doubles with each failure, up to
`--observe-interval`. A few dead nodes thus do not keep the workers from the nodes that answer.

`phase`, `os` and `config.running` are what the controller read last. When it no longer reaches
the node, it keeps them, turns `Ready` to `False` and `UpToDate` to `Unknown`: a node that was
`Running` stays `Running` until the controller reads it again, and `Ready` says whether that is
current.

`UpToDate` compares the config the node runs with its desired config:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `UpToDate` | The node runs its desired config. |
| `False` | `ConfigDrift` | The node runs another config. The message names both versions. |
| `Unknown` | `NotObserved` | The controller has not read the config the node runs, or its last read failed. The message names the config it last read, if any. |

[Members and desired config versions](fleet.md#members-and-desired-config-versions) lists the
reasons that leave `desired` unknown.

`Ready` says whether the controller reaches the node:

| Status | Reason | Meaning |
|---|---|---|
| `True` | `Reachable` | The node answers with its node certificate. |
| `False` | `Unreachable` | The node does not answer, or presents a certificate the fleet's CAs did not issue. The message gives the error. |
| `False` | `OtherNode` | The node at the address is another node of the fleet. |
| `False` | `NotInstalled` | The node says it waits in maintenance mode. The Machine's phase is `Maintenance` and `Installed` is `False`. |
| `False` | `SecretsBehind` | The node holds a newer trust generation than the store, so the store is an older copy. Restore the newer one. |
| `False` | `NoCluster` | The Machine's pool does not exist. |
| `False` | `NoFleet` | The namespace holds no Fleet, or several. |
| `False` | `NoSecrets` | The secrets store cannot be read. The message gives the error. |

A Machine without an address stays `Pending` with `AddressKnown=False`, reason `NoAddress`.

A node says it runs in maintenance mode over a connection the controller has not verified:
whoever answers at the address can say so. `Maintenance` therefore means that the address answers
as a node in maintenance mode, not that the Machine's node does. The controller does not install
nodes yet; when it does, it pins the certificate the node presents before it sends anything.
