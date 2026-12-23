---
title: "Provisioning"
description: "How the chalkos controller makes the infrastructure of a cluster from ProvisionClasses and Provisions, and how to write a class"
---

# Provisioning

A Provision asks the controller for infrastructure: virtual machines that join a MachinePool, or a
load balancer in front of a cluster's API. A ProvisionClass says how that infrastructure is made.
The controller renders the class's resource graph for each Provision, applies the objects it
renders, and keeps them in step with the Provision's members. The graph also emits the Machines
and Endpoints that stand for what it made, and the controller installs and runs those as it does
hand-written ones.

The controller comes with no classes. A platform admin writes them, or copies and adapts the two
example classes in
[`examples/kubevirt/classes`](https://github.com/chalkos-dev/chalkos-controller/tree/main/examples/kubevirt/classes)
of the repository, part of its runnable KubeVirt example:

- `kubevirt-node` makes a KubeVirt virtual machine per member, booted from a chalkos KVM image, and
  the Machine of each.
- `service-lb` makes a Service of type LoadBalancer in front of a pool, and the Endpoint of the
  cluster's config with the address the load balancer got.

The [KubeVirt guide](../guides/kubevirt.md) applies both, lists their values, and runs a cluster
with them. `examples/kubevirt/run.sh up`, or `nix run .#kubevirt-example -- up`, brings the whole
example up on kind. The [API reference](../reference/api.md) lists the fields of ProvisionClass, Provision
and Endpoint.

[Provisioning machines](course/provisioning-machines.md), a chapter of the course, steps through a
class's graph as it becomes the objects of one member.
[The class contract](course/the-class-contract.md), a deep dive, shows what a class receives from
the controller and what its author owes in return.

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
- An `externalRef` reads no Secret. The controller may read every Secret of the namespace, so a
  class could copy a cluster's keys into any object it makes. A class can pass a Secret's name on
  to what uses the Secret.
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

## Classes and the kinds they make

The controller needs permission to make and read every kind a class names. Each example class comes
with a ClusterRole labelled `fleet.chalkos.dev/aggregate-to-controller: "true"` that grants the
controller the class's kinds other than its own, such as KubeVirt's VMs and Services. A class you
write needs such a role as well; [How to write a class](#how-to-write-a-class) describes these
roles.

A class applied before the API server serves its kinds, such as `kubevirt-node` before KubeVirt
is installed, is `Ready=False` with reason `KindNotServed`. The controller compiles it again every
`--retry-interval`, so the class turns `Ready` once KubeVirt's CRDs are installed:

```console
$ kubectl get provisionclass kubevirt-node -o jsonpath='{.status.conditions[?(@.type=="Ready")].reason}'
KindNotServed
$ kubectl get provisionclasses
NAME            READY   PERMITTED   OUTPUTS        AGE
kubevirt-node   True    True        ["Machine"]    12s
service-lb      True    True        ["Endpoint"]   12s
```

`OUTPUTS` lists the kinds of `fleet.chalkos.dev` the class makes.

## Provisions

A Provision names its class in `classRef`, and either a MachinePool in `poolRef` or a Cluster in
`clusterRef`. `values` are the class's values; the class's defaults fill in the rest, and a value
the class's schema lacks is refused. `classRef`, `poolRef` and `clusterRef` are immutable.

```console
$ kubectl -n chalkos get provisions
NAME                 CLASS           POOL            REPLICAS   RUNNING   READY   AGE
prod-api             service-lb                                           True    6m
prod-control-plane   kubevirt-node   control-plane   1          1         True    6m
prod-workers         kubevirt-node   workers         2          2         True    6m
```

`-o wide` adds the `CLUSTER` column, which a Provision of a cluster fills. `READY` is the `Ready`
condition. Its reason says where a Provision is: `ClassNotReady`, `NoPool`, `ValuesInvalid`,
`GraphFailed`, `Conflict`, `Pending`, `Removing`, `Joining` and, once every object is applied and
every member runs, `Provisioned`. [Conditions](../reference/conditions.md#provision-ready) describes
each. While members join, the message counts them:

```console
$ kubectl -n chalkos get provision prod-workers -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
1 of 2 members run
```

### Members and scaling

A Provision of a pool keeps `replicas` members. Each member has a name `<provision>-<5 random
characters>`, which its Machine and, in `kubevirt-node`, its VM take. A name is never used twice.
`status.members` lists the members, oldest first, with their states: `Pending` until the Machine
exists, `Joining` until it runs, `Running`, and `Removing` once it leaves.

```console
$ kubectl -n chalkos scale provision prod-workers --replicas 3
provision.fleet.chalkos.dev/prod-workers scaled
```

Scaling down removes members in this order: those that carry a replace request, oldest first;
then members that do not run, newest first; then the newest.

### Replacing a machine

A replace request on a Machine of a Provision replaces it: a new member, the surge, joins first,
and the old member is removed once the surge's Machine is `Joined`. A user sets the request with
the annotation `fleet.chalkos.dev/replace`, a class renders it as
`fleet.chalkos.dev/replace-requested`, and the controller sets it itself when the class renders a
new address for an installed node. The value is the reason:

```console
$ kubectl -n chalkos annotate cmach prod-workers-7xk2p fleet.chalkos.dev/replace="disk errors"
machine.fleet.chalkos.dev/prod-workers-7xk2p annotated
```

A Provision replaces one member at a time, and a replacement whose surge exists completes.
[Replacing and disrupting machines](disruptions.md) describes the member states, address changes,
how a replacement fits with pauses and runs, and the disrupt request, which holds a node while its
infrastructure interrupts it in place.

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

`status.inventory` lists the objects the Provision made, and `status.pending` the resources that
wait. A pending resource's objects stay as they are, so a value that is briefly missing removes
nothing. A deleted Provision is held by its finalizer until the controller has removed every object
of its inventory.

### Object identity

Each entry of the inventory records the uid the API server gave the object. The controller applies
and deletes an object only while its uid is the entry's, and sends that uid with each write, so a
write fails instead of taking over an object that took the name in between. An object that took the
name of one the Provision made is never changed or removed, even when it carries the Provision's
labels. The `Ready` reason is then `Conflict`, and the message names the object:

```console
$ kubectl -n chalkos get provision prod-workers -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
objects of these names exist and are not the Provision's: VirtualMachine prod-workers-7xk2p (it replaced the Provision's object of uid 5b0c9d1e-…)
```

Once that object is gone, the controller makes the Provision's object again, except a Machine,
whose member is replaced.

Removal never deletes such an object, and it does not go past it either. The object stands where
the Provision's stood, such as someone's own Machine of the name, which may use the VM the
Provision made: the objects after it in the removal order would go from under it. The controller
keeps the entry, removes nothing after it, and sets the `Ready` reason to `Conflict`. A deleted
Provision keeps its finalizer meanwhile:

```console
$ kubectl -n chalkos get provision prod-workers -o jsonpath='{.status.conditions[?(@.type=="Ready")].message}'
objects of these names exist and are not the Provision's: Machine prod-workers-7xk2p (it replaced the Provision's object of uid 5b0c9d1e-…; removal waits until someone deletes it)
```

Removal goes on once someone deletes the object. The controller checks again within 10 seconds.

An object's group, kind and name identify it, and its version is how the controller reads it. A
class that moves an object to another version its kind serves, such as `v1beta1` to `v1`, keeps the
object: the entry takes the new version and the object stays. An entry whose version the API server
no longer serves is read and removed through a version it serves, the one it prefers if the kind
has it. Before it takes an object for gone, the controller asks the API server which versions it
serves, so the entry stays while the object exists, even when its version was retired after the
controller last read through it.

An object the inventory does not name, or names by an older uid, is the Provision's only if the
controller applied it: it carries the label `fleet.chalkos.dev/provision` with the Provision's name,
and fields of the Provision's field manager `fleet.chalkos.dev/provision/<name>`. That covers a
pass whose status write was lost, such as when the controller restarts between applying an object
and recording it.

!!! warning "Upgrading from 0.7"
    Releases up to 0.7 record no uids in the inventory. An entry without a uid matches no live
    object: the controller reports the object of its name as `Conflict` and leaves it alone, and
    removal waits on it.

    Before the upgrade, let every Provision deletion in progress finish with the old controller.
    This lists the Provisions still being deleted; upgrade once it prints nothing:

    ```sh
    kubectl get provisions -A \
      -o jsonpath='{range .items[?(@.metadata.deletionTimestamp)]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}'
    ```

    After the upgrade, rebuild the inventory of each Provision an earlier release made, but only
    of a Provision that is not being deleted. A deleted Provision with an empty inventory has
    nothing left to remove, so the controller releases it and leaves its objects behind.

    First save the entries, so that you can check the rebuilt inventory against them, and make
    sure the Provision is not paused: a paused Provision runs no pass, so its inventory stays
    empty.

    ```sh
    kubectl -n chalkos get provision prod-workers \
      -o jsonpath='{range .status.inventory[*]}{.kind} {.name}{"\n"}{end}' | sort > prod-workers.before
    kubectl -n chalkos patch provision prod-workers --type=merge -p '{"spec": {"paused": false}}'
    ```

    Then remove the inventory:

    ```sh
    kubectl -n chalkos patch provision prod-workers --subresource=status --type=json \
      -p '[{"op": "remove", "path": "/status/inventory"}]'
    ```

    The next pass takes over every object the Provision applied, by the rule above, and records
    its uid. Wait for that pass, then compare. The rebuilt inventory must name every kind and name
    in the saved copy, and every entry must have a uid. An empty inventory does not pass this
    check: it means the pass has not run yet.

    ```console
    $ kubectl -n chalkos get provision prod-workers \
        -o jsonpath='{range .status.inventory[*]}{.kind} {.name} {.uid}{"\n"}{end}'
    Machine prod-workers-7xk2p 5b0c9d1e-…
    VirtualMachine prod-workers-7xk2p 8f3a61c2-…
    $ kubectl -n chalkos get provision prod-workers \
        -o jsonpath='{range .status.inventory[?(@.uid)]}{.kind} {.name}{"\n"}{end}' \
        | sort | comm -23 prod-workers.before -
    ```

    The last command prints every saved entry that the rebuilt inventory lacks or holds without a
    uid. Delete the Provision only once it prints nothing. Pause the Provision again afterwards if
    it was paused before.

    An object that was being removed is not in the new inventory and stays. Delete it by hand
    once you have checked that it is the Provision's, as described next. Its line in the saved
    copy then has no match in the rebuilt inventory: remove from `prod-workers.before` the lines
    of objects that no longer exist or are being deleted before you compare.

    To start over instead, delete the Provision and then the objects it made, and create it
    again. A `Conflict` only says that the controller cannot confirm the object is the
    Provision's. The object of that name may belong to someone else, so the conflict list is not a
    list of objects to delete. Before you delete an object by hand, check that its uid is the
    one the Provision's inventory records for it, as the controller does. The Provision keeps the
    entry while the conflict holds:

    ```sh
    kubectl -n chalkos get machine prod-workers-7xk2p -o jsonpath='{.metadata.uid}{"\n"}'
    kubectl -n chalkos get provision prod-workers \
      -o jsonpath='{range .status.inventory[?(@.name=="prod-workers-7xk2p")]}{.apiVersion} {.kind} {.uid}{"\n"}{end}'
    ```

    Delete the object only when the two uids match, for the entry of its API group and kind.
    Leave it alone when they differ or the entry records no uid: then the controller cannot tell
    it is the Provision's, and it may belong to someone else, whatever its labels say. Settle
    with its owner before you delete it.

    While such an object holds the name, the deleted Provision waits on it: it reports the object
    as `Conflict`, keeps its inventory entry and its finalizer, and stays in deletion, so a new
    Provision of the same name cannot be created. To let removal go on without the object,
    remove its entry from the Provision's inventory. The object itself stays as it is.

    Removing the entry also lets removal reach the tiers after it. The Provision then deletes the
    objects it made for that entry, such as the VM behind a Machine, even if the other owner's
    object still uses them. Before you remove a Machine's entry, check what the other owner's
    Machine uses. Remove the entries of those objects as well, so that the Provision lets go of
    them without deleting them, and delete them by hand once nothing uses them.

    Find the entry's index by its API version, kind and name, since two objects of one kind and
    name can sit in different API groups. Then remove it. The `test` operations make the patch fail without
    removing anything if the inventory changed since you read it. Read the index again and retry.

    ```sh
    kubectl -n chalkos get provision prod-workers \
      -o jsonpath='{range .status.inventory[*]}{.apiVersion} {.kind} {.name}{"\n"}{end}' \
      | grep -n 'fleet.chalkos.dev/v1alpha1 Machine prod-workers-7xk2p'
    kubectl -n chalkos patch provision prod-workers --subresource=status --type=json -p '[
      {"op": "test", "path": "/status/inventory/3/apiVersion", "value": "fleet.chalkos.dev/v1alpha1"},
      {"op": "test", "path": "/status/inventory/3/kind", "value": "Machine"},
      {"op": "test", "path": "/status/inventory/3/name", "value": "prod-workers-7xk2p"},
      {"op": "remove", "path": "/status/inventory/3"}]'
    ```

    `grep -n` counts from 1, and the patch path counts from 0: line 4 is index 3. The next pass
    removes what is left and releases the Provision. Settle with the object's owner whether it
    should stay, before you create the Provision again.

### Drift

The controller applies a class's objects with server-side apply, as the field manager
`fleet.chalkos.dev/provision/<name>`, and owns the fields the class renders. On each pass it compares
those fields with the live object and applies the object again when one is missing or holds another
value, whether or not the object's generation changed. A label someone removed, or a ConfigMap's
data edited in place, comes back on the next pass. Fields other managers set, defaults the API
server adds, and status stay as they are, and a change of them writes nothing. The API server drops
some fields when they are empty, such as `false` or `0`, so a missing field counts as applied when
the class renders it empty. A label, an annotation, or an entry of a ConfigMap's or a Secret's data
counts as missing whatever its value: one someone removed comes back even when it is `""`.

A change of a Machine or an Endpoint evaluates its Provision at once, through the label the object
had before the change. Other objects are compared on the next pass: within 10 seconds while the
Provision is not `Ready`, and after `--provision-resync` once it is. A field that the API server
stores in another form than the class renders it, such as a quantity `1024Mi` that it keeps as `1Gi`,
is applied again on every pass. Such an apply changes nothing.

## How to write a class

A class is YAML in the same shape as the example classes, which are a starting point. To adapt an
example class, copy its file, change it, and apply the copy with `kubectl apply -f`. A class under
a new name needs a new ClusterRole name too, so that the copy does not replace the example's role.

The controller needs permission to make and read every kind a class names. Its ServiceAccount gets
the rules of every ClusterRole labelled `fleet.chalkos.dev/aggregate-to-controller=true`, so a
platform admin grants a class's kinds with such a role next to the class:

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
`patch`, `update` and `delete` on a template's resource, and `get`, `list` and `watch` on an
externalRef's.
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

The controller watches the objects of each kind a Ready class reads through an `externalRef`, so a
change of one, its status included, renders the Provisions that read it again within seconds. The
watch caches only the objects' metadata; the controller reads the objects themselves from the API
server when it renders. A change maps to the Provisions of the object's namespace whose class
names its kind: with a fixed `metadata.name`, the name must match, and with a selector free of
`${…}`, the labels must match. A name or selector with an expression matches every object of the
kind. Every `--provision-resync`, the controller renders each Provision again in any case.

!!! warning "Grant `watch` on every kind an externalRef reads"
    A class's ClusterRole must grant `watch`, next to `get` and `list`, on each kind its
    externalRefs read. Without it the class stays `Permitted=False`, and the API server refuses
    the controller's watch of that kind. Its Provisions then follow a change of those objects with
    a delay, at the latest at the next `--provision-resync`, a minute later by default. A class
    that reads its machines' addresses from Pods, as `kubevirt-node` does, can then take that long
    to notice a restarted VM.

A watch stays until the controller restarts, because controller-runtime cannot stop one. A kind
that no class reads any more, after its class was deleted or edited, keeps an idle watch until
then.

### Infrastructure that takes machines away

Infrastructure that drains, migrates or services the machines under a class tells the controller
through the class. The class renders a replace or disrupt request on the Machine from the
infrastructure's state, read through an `externalRef`, and acts on a disruption only once the
Machine's `Disruption` condition says `Approved`. It also keeps the infrastructure from taking the
machine on its own, as `kubevirt-node` does with KubeVirt's `evictionStrategy: External`. The
[class contract](../reference/class-contract.md) lists the annotations, the condition, the
`forEach` that acts on an approval, and the six rules such a class keeps.

### Editing a class

A class may be edited. The controller renders its Provisions again and applies the objects that
changed. KubeVirt marks a running VM whose spec changed as `RestartRequired` and does not restart
it, so a changed `kubevirt-node` takes effect on the VM's next restart.
