---
title: "Class contract"
description: "What a ProvisionClass receives from the chalkos controller, the rules its graph keeps, the annotations it renders on Machines, the conditions it reads, the permissions it needs and what re-renders its Provisions"
---

# Class contract

A ProvisionClass is a graph that the controller renders once per Provision. This page lists what
the controller passes to the graph, what it expects back, and how a class turns its
infrastructure's signals into replace and disrupt requests.
[Provisioning](../concepts/provisioning.md) introduces classes, and
[Replacing and disrupting machines](../concepts/disruptions.md) describes what the controller does
with the requests. The example class `kubevirt-node`, in
[`examples/kubevirt/classes`](https://github.com/chalkos-dev/chalkos-controller/tree/main/examples/kubevirt/classes),
keeps every part of the contract, and the excerpts below come from it.

## What the graph receives

The graph reads the Provision under `schema`: its name under `schema.metadata.name`, its values
with the class's defaults under `schema.spec`, and what the controller passes down under
`schema.spec.chalkos`:

| Field | Holds |
|---|---|
| `schema.spec.chalkos.cluster` | the Provision's Cluster: the one its pool names, or its `clusterRef` |
| `schema.spec.chalkos.pool` | the Provision's MachinePool; empty for a Provision of a cluster |
| `schema.spec.chalkos.members` | the members to render, each `{name: …}`, oldest first; members being removed are left out, and a surge is in the list while it joins |

The key `chalkos` of `schema` and type names starting with `chalkos` are reserved.

## Rules the graph keeps

The controller compiles each class against the API server's discovery. A class that breaks a rule
is `Ready=False` with reason `CompileFailed`, and the message names the rule:

- Every object is namespaced and lives in the Provision's namespace: a template names no
  namespace, and an `externalRef` reads in the Provision's namespace alone.
- Each resource has a fixed `apiVersion` and `kind`.
- An `externalRef` reads no Secret. The controller may read every Secret of the namespace, so a
  class could copy a cluster's keys into any object it makes. A class can pass a Secret's name on
  to what uses the Secret.
- A resource that makes Machines iterates `${schema.spec.chalkos.members}` with one `forEach`
  variable and names each Machine after its member, `${m.name}`. The controller picks the member
  names, so it knows which Machine belongs to which member.

```yaml
- id: machines
  forEach:
    - m: "${schema.spec.chalkos.members}"
  template:
    apiVersion: fleet.chalkos.dev/v1alpha1
    kind: Machine
    metadata:
      name: "${m.name}"
```

The controller applies every object with server-side apply, as the field manager
`fleet.chalkos.dev/provision/<provision>`, and labels it `fleet.chalkos.dev/provision=<provision>`.
Machines and Endpoints also get `fleet.chalkos.dev/cluster=<cluster>`.

## Annotations a class renders

A class sets requests in the Machine template's `metadata.annotations`. The value is the reason,
free text that people read in events and conditions, so it says what the infrastructure says, such
as `evacuating from chalkos-e2e-worker3`. `omit()` renders no annotation, which is no request:

| Annotation | Request |
|---|---|
| `fleet.chalkos.dev/replace-requested` | Replace the machine: a new member joins, then this one is removed. Only on Machines of a Provision. |
| `fleet.chalkos.dev/disrupt-requested` | Hold the node while the infrastructure interrupts it in place, and release it once the annotation is gone. |

The users' keys, `fleet.chalkos.dev/replace` and `fleet.chalkos.dev/disrupt`, are not the class's to
render. Each writer owns its key, so a class that stops rendering its request never removes a
user's.

`kubevirt-node` renders a replace request from the VM instance's `status.evacuationNodeName`, which
KubeVirt sets when the VM's host drains:

```yaml
- id: machines
  forEach:
    - m: "${schema.spec.chalkos.members}"
  template:
    apiVersion: fleet.chalkos.dev/v1alpha1
    kind: Machine
    metadata:
      name: "${m.name}"
      annotations:
        fleet.chalkos.dev/replace-requested: >-
          ${vmis.exists(v, v.metadata.name == m.name && v.status.?evacuationNodeName.orValue('') != '')
            ? 'evacuating from ' + vmis.filter(v, v.metadata.name == m.name)[0].status.evacuationNodeName
            : omit()}
```

## Conditions a class reads

A class reads one condition: a Machine's `Disruption` with reason `Approved`. It means the node is
held and the infrastructure may interrupt it now. `status: "True"` alone is not enough, because it
also covers `Pending`, before the node is held, and `Returning`, after the infrastructure is done.
[Conditions](conditions.md#disruption) lists the other reasons.

## Acting on an approval

`includeWhen` decides per resource and sees no `forEach` variable, so it cannot pick out one
member. A per-Machine action is therefore a `forEach` over the approved Machines of the graph's
own `machines` resource. The graph reads those Machines as the API server holds them, status
included:

```yaml
- id: maintenance
  forEach:
    - m: "${machines.filter(x, x.?status.?conditions.orValue([]).exists(c, c.type == 'Disruption' && c.reason == 'Approved'))}"
  template:
    apiVersion: example.com/v1
    kind: HostMaintenance
    metadata:
      name: "${m.metadata.name}"
    spec:
      host: "${m.metadata.name}"
```

`x.?status.?conditions` reads a Machine without a status as having no conditions. The shorter
`x.status.?conditions` fails on a Machine that has no status yet, such as a surge that was just
applied, and the whole `maintenance` resource then stays pending.

Once the request clears, the Machine leaves `Approved` and the object leaves the graph, so the
controller deletes it. Deleting it must not undo the infrastructure's work. A class whose action
must outlive the approval keeps its request rendered until the action has finished, for example by
reading the action's own objects through an `externalRef`.

## Rules for requests

1. Render requests on the Machines, as described in
   [Annotations a class renders](#annotations-a-class-renders), with `omit()` for none.
2. Read what a request is based on through an `externalRef`, and grant `watch` on its kind, so a
   change of it renders the Provision again within seconds.
3. Act on a disrupt request only once the Machine's `Disruption` reason is `Approved`, through a
   `forEach` over the approved Machines.
4. Clear a disrupt request once the infrastructure is done, and not before. A cleared request is
   the signal that the controller may check the node and release it.
5. Do not clear a replace request to cancel it. Once the surge exists, the replacement completes
   whether the request stands or not.
6. Keep the infrastructure's own interruption from bypassing the request. KubeVirt does this with
   `evictionStrategy: External`: a drain of the VM's host neither evicts nor migrates the VM, and
   its eviction is refused until the controller removes the VM.

```yaml
spec:
  template:
    spec:
      # A drain of the host neither evicts nor migrates the VM: KubeVirt refuses the
      # launcher pod's eviction and sets the VMI's status.evacuationNodeName, which the
      # machines resource turns into a replace request.
      evictionStrategy: External
```

## Permissions

The controller needs a permission for every kind a class names, which a ClusterRole labelled
`fleet.chalkos.dev/aggregate-to-controller: "true"` grants it:

| Resource | Verbs |
|---|---|
| `template` | `get`, `create`, `patch`, `update`, `delete` |
| `externalRef` | `get`, `list`, `watch` |

The class's `Permitted` condition lists each missing verb.
[How to write a class](../concepts/provisioning.md#how-to-write-a-class) shows such a ClusterRole,
and its warning describes what a missing `watch` costs. The ClusterRole of `kubevirt-node`:

```yaml
rules:
  - apiGroups: [kubevirt.io]
    resources: [virtualmachines]
    verbs: [get, list, watch, create, update, patch, delete]
  - apiGroups: [kubevirt.io]
    resources: [virtualmachineinstances]
    verbs: [get, list, watch]
  - apiGroups: [""]
    resources: [pods]
    verbs: [get, list, watch]
```

## What renders a Provision again

The controller renders a Provision again, and applies the objects that changed, when:

| Change | Delay |
|---|---|
| The Provision's spec | at once |
| Its class, its spec or its status | at once |
| A Machine or Endpoint labelled with the Provision, status included | at once |
| Its MachinePool's or Cluster's spec | at once |
| An object of a kind an `externalRef` of its class reads, status included, with `watch` granted | at once; see below |
| Nothing, while the Provision's `Ready` is not `True` | every 10 seconds |
| Nothing, while it is `True` | every `--provision-resync` (1 minute) |

A Machine's change renders its Provision, so a Machine turning `Approved` brings the approved
Machine into the class's `forEach` at once.

For `externalRef` kinds, the controller watches only the objects' metadata, and reads the objects
themselves when it renders. A change maps to the Provisions of the object's namespace whose class
names its kind: with a fixed `metadata.name` the name must match, and with a selector free of
`${…}` the labels must match. A name or selector with an expression matches every object of the
kind. A watch stays until the controller restarts, because controller-runtime cannot stop one.
