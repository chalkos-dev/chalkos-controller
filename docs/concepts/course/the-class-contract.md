---
title: "The class contract"
description: "A deep dive of the course: what a ProvisionClass receives from the controller, what its author owes in return, and the code that holds each side to it"
---

# The class contract

A deep dive of [the course](../index.md#the-course), to read after
[chapter 6](provisioning-machines.md). It takes about 50 minutes: 20 for this page and 30 for its
readings. The homework is optional.

## The problem

Chapter 6 followed the class `kubevirt-node` from a Provision to a joined node, and through a
host drain. The class worked because its author and the controller agree on far more than the
types of the API say.

The controller links no code of any infrastructure. It knows no VirtualMachine, no bare-metal
host and no cloud instance. A platform admin teaches it one with a ProvisionClass, a graph of
templates and CEL expressions. The graph cannot call the controller, and the controller cannot
ask the graph a question. All that the two tell each other is a field of some object.

A compiler finds few of the mistakes this allows:

- A graph that names its own Machines leaves the controller unable to say which machine is
  which member.
- A graph whose infrastructure deletes a VM on a drain takes an etcd voter away, and the cluster
  learns of it from a missing node.
- A graph that acts as soon as a condition turns `True`, and does not read its reason, lets a
  server reboot that nobody has drained.

The contract is the list of what each side may assume of the other. This page takes it rule by
rule: who keeps the rule, what holds them to it, and where `kubevirt-node` keeps it. The reader
it has in mind writes a class for another kind of infrastructure.

## The picture

Five ideas carry the contract:

- The controller owns the members. It picks every name, decides how many members a Provision
  has and when one is replaced, and hands the graph a list. The graph turns the list into
  objects. It adds no member and drops none.
- The two sides meet in the Machine. A class renders its name, its spec and two annotations.
  The controller writes its status. The graph reads the Machine back as the API server holds
  it, status included.
- A signal crosses in four hops, and each hop is an object. The state of the infrastructure
  comes in through an `externalRef`. A request goes out as an annotation. The controller answers
  with a condition. The class acts through a `forEach` over the Machines that carry the answer.
- Some rules are checked and the others are kept. The controller compiles every class and
  refuses a graph of the wrong shape. It cannot check conduct, such as a request that is cleared
  only when the work is done. The author keeps those rules, and a cluster pays for a broken one.
- A class asks and never takes. The controller decides when a node may go: after its
  replacement has joined, or after the flavor's gates and a drain. So a class also keeps its
  infrastructure from taking a machine by itself.

### Each rule and what it connects

The figure shows the controller, the graph of `kubevirt-node` and the namespace of the Provision
`prod-workers`, with one Machine of the pool. Choose a part to read the rule that it stands for,
the code that holds the rule and what `kubevirt-node` does about it.

<figure class="course-figure" id="fig-contract">
--8<-- "docs/concepts/course/figures/contract-parties.svg"
<figcaption>The controller, the graph of the class kubevirt-node and the objects in the namespace
of the Provision. Every arrow is a field that one side writes and the other reads.</figcaption>
</figure>

<div class="course-explore" data-figure="fig-contract" markdown>

What the graph receives { data-part="schema" data-lit="members f-members" }
:   The graph reads its Provision under `schema`: the name as `schema.metadata.name`, the values
    over the class's defaults under `schema.spec`, and three fields of the controller under
    `schema.spec.chalkos`: `cluster`, `pool` and `members`. `Instance` in
    `pkg/provision/instance.go` builds this object. A class has no CRD, so `Instance` runs the
    API server's own code to prune, default and validate the values against the class's schema.
    The key `chalkos` is reserved. A class that declares it, or a type whose name starts with
    it, does not compile, and a Provision whose `values` set it is `ValuesInvalid`. A Provision
    without a pool, as one of `service-lb`, receives its cluster, an empty `pool` and no
    members. `kubevirt-node` reads all three fields, for its labels, its selectors and its two
    `forEach`.

Members { data-part="members" data-lit="f-members schema" }
:   `Members` in `pkg/provision/members.go` moves the members one step towards `replicas` on
    every pass, and `Active` hands the graph those that are not being removed, oldest first. A
    name is the Provision's name, a dash and five random characters, and no name is used twice.
    A member that is being replaced stays in the list, and so does the surge that replaces it,
    so the graph renders both. The reconciler writes the list to the Provision's status before
    the graph makes anything, so a class never sees a name that the controller could forget.

Machines take their members' names { data-part="machines" data-lit="schema members f-members f-render" }
:   A resource that makes Machines iterates `${schema.spec.chalkos.members}` with one `forEach`
    variable and names each Machine `${m.name}`. `machineRules` in `pkg/provision/rules.go`
    compares the text of the template, so `${m.name}-node` breaks the rule as a fixed name
    does. In return the controller finds a member's Machine by its name alone, and reads the
    member's state, its `Joined` condition and its requests from it. `kubevirt-node` names each
    VirtualMachine `${m.name}` too. No rule asks for that. KubeVirt gives the instance its VM's
    name, which is how the class finds the VMI of a member.

A fixed kind for each resource { data-part="check" data-lit="vms machines refs action" }
:   `Engine.Check` in `pkg/provision/engine.go` compiles the graph with KRO's compiler against
    the API server's discovery, and then applies the controller's own rules. A resource is a
    template or an `externalRef`, and its `apiVersion` and `kind` hold no expression. An
    `externalRef` reads no Secret, because the controller may read the secrets stores. The
    controller needs every kind before a Provision exists: it asks for its permissions on each
    and watches what the class reads. A class that breaks a rule is `Ready=False` with the
    reason `CompileFailed`, and its Provisions wait with `ClassNotReady`. A kind that the API
    server does not serve yet gives the reason `KindNotServed`. In both cases the reconciler
    compiles the class again every `--retry-interval`, 30 seconds by default.

One namespace { data-part="namespace" data-lit="check infra" }
:   Every object that a class makes or reads is namespaced and lives in the namespace of its
    Provision. A template that sets `metadata.namespace` does not compile, a cluster-scoped kind
    does not compile either, and the loop reads an `externalRef` in the Provision's namespace
    alone. A class therefore cannot read a Node of the management cluster. `kubevirt-node`
    learns that a host drains from a namespaced object: KubeVirt writes the host's name into
    the status of the VMI.

What the loop adds { data-part="loop" data-lit="f-render f-vms" }
:   `Loop.apply` in `pkg/provision/loop.go` applies each rendered object with server-side
    apply, as the field manager `fleet.chalkos.dev/provision/<provision>`, and forces ownership
    of the fields that the class renders. It sets the label `fleet.chalkos.dev/provision` on
    every object, and `fleet.chalkos.dev/cluster` on Machines and Endpoints, whatever the
    template says. A field that the class stops rendering goes with the next apply, because
    server-side apply removes what its manager no longer sends. That is how a request leaves a
    Machine, and why `omit()` is the way to render none.

The address { data-part="m-spec" data-lit="machines refs f-read infra f-render" }
:   A class renders the spec of a Machine like any template: `clusterRef`, `poolRef`, `facts`
    and the `address` at which the controller reaches chalkd. `kubevirt-node` takes the address
    from the running launcher pod of the member. While one member has no such pod, the
    expression has no value and the resource `machines` is pending as a whole: the loop applies
    none of its Machines, and a request for another member waits with them. An expression that
    cannot fail for one member keeps the others moving. A Machine whose node was installed
    keeps its address, and a class that renders another one has the member replaced.

The replace request { data-part="m-replace" data-lit="machines f-render members infra" }
:   `fleet.chalkos.dev/replace-requested` asks for another machine in place of this one. The
    value is the reason, which people read in events, in the Machine's `Replacement` condition
    and in the Provision's `Ready` message, so it says what the infrastructure says. An empty
    value is no request, as is no annotation. `Members` answers with a surge and removes the old
    member once the surge has joined. A request that clears before the surge exists cancels the
    replacement. After that the replacement completes whatever the class renders, so clearing a
    request is no way to cancel. `kubevirt-node` renders the request from
    `status.evacuationNodeName` of the member's VMI.

The disrupt request { data-part="m-disrupt" data-lit="machines f-render machine-rec" }
:   `fleet.chalkos.dev/disrupt-requested` asks the controller to hold the node while the
    infrastructure interrupts it in place. The class keeps the request rendered until the
    infrastructure is done, and no longer: the cleared request is the one signal on which the
    controller waits for the node and releases it. `kubevirt-node` renders none. The keys of
    users, `fleet.chalkos.dev/replace` and `fleet.chalkos.dev/disrupt`, are not for a class to
    render. Each writer owns its key, and the controller reads the user's first. A user's
    request stands when a class drops its own.

The approval { data-part="m-status" data-lit="machine-rec f-status" }
:   A class reads one condition of the controller: `Disruption` with the reason `Approved`. The
    disrupt Operation sets it when the node is held. It writes the Machine first and its own
    status second, because it approves once and the class must not miss it. The status `True`
    says less. It also covers `Pending`, before the node is held, and `Returning`, after the
    request cleared. A class needs no other condition. `Replacement` and `Joined` are for the
    controller to act on.

Acting on an approval { data-part="action" data-lit="m-status f-approved machines" }
:   `includeWhen` decides for a whole resource and sees no `forEach` variable, so it cannot
    pick one member. An action for one Machine is a resource with a `forEach` over the class's
    own `machines`, filtered to the approved ones. The graph holds those Machines as live
    objects: `WalkGraph` in `pkg/provision/walk.go` publishes what the loop applied or read
    back, status included. When the reason leaves `Approved`, the object leaves the graph and
    the loop deletes it, so its deletion must not undo the work. `kubevirt-node` has no such
    resource, because a replacement needs no approval. The second figure follows a class that
    has one.

Reading the infrastructure { data-part="refs" data-lit="f-read infra watch" }
:   An `externalRef` reads objects and never writes them: one by its name, or a list by a label
    selector. The loop reads them from the API server at every evaluation, past the
    controller's cache. A named object that does not exist leaves its resource pending. What a
    request rests on comes in this way. `kubevirt-node` has two such resources: `vmis` for the
    drain of a host and `launchers` for the address.

What evaluates a Provision again { data-part="watch" data-lit="refs infra m-status f-approved" }
:   Nothing notifies a graph. A signal is as fast as the next evaluation. The reconciler
    evaluates a Provision at once after a change of its spec, of its class, of a Machine or an
    Endpoint that carries its label, status included, and of the spec of its MachinePool or
    Cluster. For each kind that a Ready class reads, `refWatches` in
    `pkg/controllers/refwatch.go` watches the objects' metadata. A change evaluates the
    Provisions of the object's namespace whose class may read the object. A name or a selector
    that holds an expression matches every object of the kind, as both selectors of
    `kubevirt-node` do. Without a change, a Provision is evaluated every 10 seconds while it is
    not `Ready`, and every `--provision-resync` once it is, a minute by default.

Keeping the infrastructure from acting alone { data-part="infra" data-lit="vms f-vms refs f-read" }
:   A request is worth nothing when the infrastructure takes the machine before the controller
    answers. The class sets its infrastructure up so that an interruption waits.
    `kubevirt-node` gives each VM the eviction strategy `External`. KubeVirt then neither
    evicts nor migrates the VM of a draining host. It refuses the eviction of the launcher pod
    and writes the host's name to `status.evacuationNodeName`. The drain blocks until the
    controller has removed the old member's VM. No code of the controller checks this rule.

The other templates { data-part="vms" data-lit="f-vms infra schema" }
:   The rest of a graph is the class's own: any namespaced kind, in the order that the
    references between its resources give. In `kubevirt-node`, `vms` makes a VirtualMachine
    with a root disk for each member. It labels the VM's template with the cluster, the pool
    and the member. KubeVirt copies those labels to the VMI and to the launcher pod, and the
    selectors of `vmis` and `launchers` find them by the labels.

Permissions { data-part="role" data-lit="check vms refs" }
:   The controller's ServiceAccount is bound to the ClusterRole `chalkos-controller-provision`.
    That role has no rule of its own. It aggregates every ClusterRole with the label
    `fleet.chalkos.dev/aggregate-to-controller: "true"`, and a class comes with one for the
    kinds it names. The class reconciler asks the API server about each verb with a
    `SelfSubjectAccessReview`: `get`, `create`, `patch`, `update` and `delete` on the resource
    of a template, and `get`, `list` and `watch` on that of an `externalRef`. The class's
    `Permitted` condition lists what is missing. It holds no Provision back. The API server
    refuses what the controller may not do, and the Provision reports `GraphFailed`.

What the controller owes a request { data-part="machine-rec" data-lit="f-status m-status m-disrupt" }
:   The controller holds one node of a cluster at a time, because the disrupt Operation keeps
    the cluster's Lease. It approves only after the flavor's `beforeReboot` gates and actions
    ran, and it does not approve a second time when it resumes. It keeps the node held for as
    long as the request stands, and records the warning `DisruptionOverdue` after
    `--disruption-overdue`, an hour by default. A Machine whose node was never installed is
    approved at once, since nothing runs there to hold.

</div>

### A disruption from the side of the class

A drained host cannot hand a VM back, so `kubevirt-node` asks for a replacement and never for a
disruption. A class for servers that are serviced in place needs the other request, and with it
the two parts of the contract that `kubevirt-node` leaves out. The figure follows such a class.
Its kind `HostMaintenance` is the example of the reference page and stands for whatever the
infrastructure offers. Chapter 6 told the controller's side of these steps. Watch the three
resources of the graph here, and what each one renders.

<figure class="course-figure" id="fig-handshake">
--8<-- "docs/concepts/course/figures/contract-handshake.svg"
<figcaption>A class for servers that are updated in place, one Machine of its Provision and the
Operation that holds the node.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-handshake" markdown>

1. The infrastructure decides that a server needs new firmware, and says so on an object of its
   own. The resource `hosts` reads the objects of that kind in the Provision's namespace. The
   controller watches the kind, so the change evaluates the Provision within seconds.
   { data-lit="infra f-signal ref" data-set="infra=trial" data-text="infra-note='an update is due' ref-note='reads: an update is due'" }
2. `machines` renders `fleet.chalkos.dev/disrupt-requested` on the Machine of that server, with
   the reason as its value, and `omit()` for every other member. The loop applies the Machine as
   the Provision's field manager. The class does nothing else yet: `maintenance` iterates the
   approved Machines, and there is none.
   { data-lit="machines f-request ann action" data-set="ann=written" data-text="machines-note='renders the reason' ann-note='firmware: bmc 2.14'" }
3. The controller takes over. The Machine reconciler creates the Operation, which waits for the
   cluster's Lease and then holds the node with the flavor's steps before a reboot. All the
   while the condition is `True` with the reason `Pending`. A filter on the status would hand
   the server to the infrastructure now, before the drain.
   { data-lit="cond op f-hold node action" data-set="cond=staged op=trial node=inactive" data-text="cond-note='True, reason Pending' op-note='holds the node' node-note='held: drained'" }
4. The node is held, and the Operation approves. The reason turns `Approved`, and the message
   ends with the class's own reason. A change of a Machine evaluates its Provision at once. The
   filter of `maintenance` now keeps one Machine, the resource renders one `HostMaintenance`
   with the Machine's name, and the loop applies it.
   { data-lit="cond f-approved action f-act object" data-set="cond=trusted object=active f-act=active" data-text="cond-note='True, reason Approved' op-note='approved, reads the request' action-note='iterates one Machine' object-note='for prod-workers-94255'" }
5. The infrastructure acts on the object and takes the server down. `hosts` still reads
   unfinished work, so `machines` keeps the request. The Operation reads the request every
   `--run-poll`, 3 seconds by default, and does nothing else. It cannot undo an interruption,
   so it waits for as long as the request stands.
   { data-lit="infra object f-interrupt node ann" data-set="node=empty f-interrupt=active" data-text="infra-note='updates the firmware' node-note='down for the update'" }
6. The infrastructure records that it is done. `hosts` reads that, `machines` renders `omit()`,
   and the apply removes the annotation. The Operation finds no request and sets the reason
   `Returning`. The Machine leaves the filter, `HostMaintenance` leaves the graph, and the loop
   deletes it. The infrastructure must treat that deletion as the end of a finished job.
   { data-lit="infra f-signal ref machines f-request ann cond action object" data-set="infra=active ann=empty cond=staged object=absent f-act=absent f-interrupt=absent" data-text="infra-note='the update is done' ref-note='reads: the update is done' machines-note='renders no request' ann-note='removed' cond-note='True, reason Returning' op-note='waits for the node' action-note='iterates no Machine' node-note='boots'" }
7. The controller waits until the node is healthy and passes the flavor's `ready` gates, and
   runs the steps after a reboot. The condition turns `False` with the reason `Done`, and the
   Operation succeeds. The class rendered a request and an action, and decided nothing about
   the node.
   { data-lit="op f-hold node cond" data-set="node=active op=active cond=active" data-text="node-note='in service, released' op-note='Succeeded' cond-note='False, reason Done'" }

</div>

The condition is `True` from step 3 to step 6. Its reason is `Approved` in steps 4 and 5 alone,
and those are the steps in which the server may go down. A class whose action must outlive the
approval keeps its request rendered until the action has finished. It reads the action's own
state through an `externalRef` for that.

## Read

Read these sections in this order. They take about 30 minutes. Each one comes with something to
look for.

1. [Class contract](../../reference/class-contract.md), the whole page, 10 minutes. Look for the
   six rules for requests, and decide for each whether any code can check it.
2. [Classes and the kinds they make](../provisioning.md#classes-and-the-kinds-they-make) and
   [How to write a class](../provisioning.md#how-to-write-a-class), 6 minutes. Look for what a
   missing `watch` costs, and for how long a watch on a kind stays.
3. [When a request goes away](../disruptions.md#when-a-request-goes-away), 1 minute. Look for
   the infrastructure that drops its signal by itself.
4. [When a disruption does not go as asked](../disruptions.md#when-a-disruption-does-not-go-as-asked),
   4 minutes. Look for what the infrastructure sees in each row: most of the time it sees a
   request that is not yet approved.
5. [Disruption](../../reference/conditions.md#disruption),
   [Permitted](../../reference/conditions.md#permitted) and the
   [Ready condition of a Provision](../../reference/conditions.md#provision-ready), 4 minutes.
   Look for the reasons that a class's author meets first.
6. [kubevirt-node](../../guides/kubevirt.md#kubevirt-node) in the KubeVirt guide, 5 minutes. Look
   for the limits that the class takes over from its network binding.

## In the code

The controller's half of the contract fits in one struct. It is all that a graph learns about
its Provision beyond the values:

```go title="pkg/provision/instance.go"
--8<-- "pkg/provision/instance.go:chalkos"
```

The rule on names is a test's table. `machineClass` builds a class with one resource that makes
Machines, from a `forEach` and a name, and the second column is a part of the message that the
class's `Ready` condition then carries:

```go title="pkg/provision/rules_test.go"
--8<-- "pkg/provision/rules_test.go:cases"
```

`kubevirt-node` keeps three rules of conduct in a few lines each. It renders its request on the
Machine, from the VMI of the member's name, with `omit()` for none:

```yaml title="examples/kubevirt/classes/kubevirt-node.yaml"
--8<-- "examples/kubevirt/classes/kubevirt-node.yaml:request"
```

It keeps KubeVirt from taking the VM by itself, in the template of `vms`:

```yaml title="examples/kubevirt/classes/kubevirt-node.yaml"
--8<-- "examples/kubevirt/classes/kubevirt-node.yaml:eviction"
```

And its ClusterRole grants `watch` on both kinds that the class reads:

```yaml title="examples/kubevirt/classes/kubevirt-node.yaml"
--8<-- "examples/kubevirt/classes/kubevirt-node.yaml:role"
```

On the controller's side, one function decides whose request counts:

```go title="pkg/controllers/provision.go"
--8<-- "pkg/controllers/provision.go:replace-reason"
```

Chapter 6 maps the mechanism to its files. This table maps each rule to what holds it:

| Rule | Held by |
| --- | --- |
| `chalkos` is reserved in a schema, in types and in values | `classSchema` in `pkg/provision/translate.go`, `Instance` in `pkg/provision/instance.go` |
| A template names no namespace | `toRGD` in `pkg/provision/translate.go` |
| Templates and externalRefs alone, a fixed kind, no cluster-scoped kind, no Secret read | `Engine.Check` in `pkg/provision/engine.go` |
| Machines iterate the members and take their names | `machineRules` in `pkg/provision/rules.go` |
| An externalRef reads in the Provision's namespace | `Loop.read` in `pkg/provision/loop.go` |
| The labels and the field manager of every object | `Loop.apply` and `fieldManager` in `pkg/provision/loop.go` |
| A user's request before the class's | `replaceReason` in `pkg/controllers/provision.go`, `disruptRequest` in `pkg/controllers/disruption.go` |
| A replacement completes once its surge exists | `Members` in `pkg/provision/members.go` |
| The approval reaches the Machine first, and once | `Approve` and `Recover` in `pkg/controllers/disruption.go` |
| The node stays held while the request stands | `handOver` in `pkg/ops/disrupt.go` |
| The verbs on each kind | `verbs` and `missing` in `pkg/controllers/provisionclass.go` |
| The aggregated role | `config/rbac/provision_role.yaml` |
| Which change evaluates which Provision | `SetupWithManager` in `pkg/controllers/provision.go`, `refMatches` in `pkg/controllers/refwatch.go` |
| The rules for requests, 2 to 6 of the reference | the class's author |

## Check yourself

Answer each question before you open it.

??? question "A class reads the Nodes of the management cluster through an externalRef, to find hosts that drain. What does the controller do with it?"

    It refuses the class. `Engine.Check` allows namespaced kinds alone, and the class is
    `Ready=False` with the reason `CompileFailed` and the message `resource nodes: nodes is
    cluster-scoped; a class makes and reads namespaced objects alone`. No Provision of the class
    is evaluated. The signal has to arrive on a namespaced object of the Provision's namespace.
    `kubevirt-node` reads it from the VMI, whose status names the draining host.

??? question "The ClusterRole of a class grants get and list on the kind of its externalRef, and no watch. A host drains. When does the Machine carry the request?"

    At the next evaluation that something else causes, which is up to `--provision-resync`
    later, a minute by default. The class is `Permitted=False` with a message that starts
    `missing: watch`, and the controller cannot follow the kind. The Provisions still work,
    since `Permitted` holds none back. A class that reads its machines' addresses from pods
    notices a restarted VM as late as that.

??? question "A class filters its approved Machines with c.status == 'True' in place of the reason. Name the two moments at which its action is wrong."

    Before the hold and after the work. From the request to the approval the condition is
    `True` with the reason `Pending`, so the action exists while the node still runs its
    workloads, and for a control plane before any check of etcd's quorum. After the request
    cleared, the reason is `Returning`, which is `True` as well. The action then stays in the
    graph until the node was released, although the infrastructure said it was done.

??? question "A host drains for 20 seconds, and then the admin uncordons it. Is the VM of kubevirt-node on that host still replaced?"

    Yes. KubeVirt keeps `status.evacuationNodeName` on the VMI until the VMI is gone, so the
    class keeps rendering the request, and an uncordon changes nothing. Even a request that
    cleared would not stop a replacement whose surge exists: the Provision copied the reason to
    the member when it added the surge. Only a request that clears before that, as after a
    restart of the VM, cancels.

??? question "An operator sets fleet.chalkos.dev/disrupt by hand on a Machine whose class also renders a disrupt request. The infrastructure finishes, and the class renders omit(). Is the node released?"

    No. The class's annotation goes with the next apply, and the operator's stays, because each
    writer owns its key. `disruptRequest` returns the user's value first, so the request still
    stands and the Operation keeps the node held. The class's action object is still there
    too, since the reason stays `Approved`. The node is released once the operator removes
    their annotation.

## Homework

Each exercise stands alone. They need a checkout of chalkos-controller and Nix, and no cluster.
The tests start the API server of the test environment themselves, which takes a few seconds.
Run the commands from the root of the checkout.

### Observe: three edits of kubevirt-node

About 15 minutes. Make each of these edits to
`examples/kubevirt/classes/kubevirt-node.yaml`, one at a time. Before you run the test, write
down whether the class compiles and what the controller would report. Undo each edit before the
next.

1. In the resource `machines`, change the name to `"${m.name}-node"`.
2. In the resource `vms`, add `namespace: kubevirt-vms` under the first `metadata`.
3. In the request, change `: omit()}` to `: ''}`.

```sh
nix develop -c go test ./pkg/provision -run 'TestExampleClasses/kubevirt-node$'
```

??? success "What the test prints"

    The first two do not compile, and the message is the one the class's `Ready` condition
    carries:

    ```text
    --- FAIL: TestExampleClasses (3.03s)
        --- FAIL: TestExampleClasses/kubevirt-node (3.03s)
            classes_test.go:146: resource machines makes Machines, so each must be named "${m.name}", its member's name
    ```

    ```text
            classes_test.go:146: resource vms names a namespace; every object is in the Provision's namespace
    ```

    The third compiles. The test fails because its output differs from the golden file, and
    prints what the class rendered. The Machine now carries the annotation with an empty
    value:

    ```text
                kind: Machine
                metadata:
                  annotations:
                    fleet.chalkos.dev/replace-requested: ""
                  name: w-abcde
    ```

    The controller reads an empty value as no request, so nothing breaks. `omit()` renders no
    key at all, which keeps the Machine free of an annotation that asks for nothing. Do not run
    the test with `-update`.

### Read: what the controller does with a class's objects

About 20 minutes. Read `refMatches` and `refTargets` in `pkg/controllers/refwatch.go`,
`decideApply` and `recreated` in `pkg/provision/decide.go` and `pkg/provision/kinds.go`, and
`handOver` in `pkg/ops/disrupt.go`. Answer from the code:

1. A pod that belongs to no cluster restarts in the namespace `prod`, which holds the
   Provisions `prod-control-plane` and `prod-workers` of `kubevirt-node` and `prod-api` of
   `service-lb`. Which Provisions does the controller evaluate?
2. Someone deletes the VirtualMachine of a member by hand, and someone else deletes the Machine
   of another member. What does the loop do with each?
3. A class clears its disrupt request while the Operation still drains the node. What does the
   hand-over return, and what happens to the node?
4. How does the Operation notice that a request cleared after the approval, and how fast?

??? success "Answers"

    1. `prod-control-plane` and `prod-workers`. Both selectors of `kubevirt-node` hold a
       `${…}` expression, and `refMatches` then takes every object of the kind as a match.
       `service-lb` has no `externalRef`, so `refTargets` finds nothing for `prod-api`. A
       selector without an expression would narrow the first two as well.
    2. It makes the VirtualMachine again under its old name, and leaves the Machine
       deleted. `recreated` is false for a Machine alone: `decideApply` returns `gone`,
       the member turns `Removing` and the replica count adds a member under a new name.
    3. `handOver` reads the request before it approves, finds none and returns
       `engine.ErrNotHandedOver`. The engine releases the node without waiting for a boot, and
       the Machine's condition turns `False` with the reason `Cancelled`.
    4. `handOver` reads the Machine's annotations past the cache in a loop, once every
       `env.Poll`, which is `--run-poll`. When both keys are empty it calls `Returned`, which
       sets the reason `Returning`.

### Change: act on an approval

About 25 minutes. Write the part of the contract that `kubevirt-node` lacks, and find out what a
careless filter does. Save this as `pkg/provision/approval_test.go`. The class makes a Machine
for each of two members and a `Gadget`, a kind of the test environment, for each Machine that
the filter keeps. `render` gives every Machine the status of its last argument.

```go
package provision_test

import (
	"bytes"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	api "github.com/chalkos-dev/chalkos-controller/pkg/api/v1alpha1"
	"github.com/chalkos-dev/chalkos-controller/pkg/provision"
)

// approved picks the Machines that the resource maintenance acts on.
const approved = "${machines.filter(x, x.status.conditions.exists(c, c.type == 'Disruption' && c.status == 'True'))}"

// A class acts on an approval through a forEach over its own Machines.
func TestActOnAnApproval(t *testing.T) {
	class := &api.ProvisionClass{ObjectMeta: metav1.ObjectMeta{Name: "metal"}, Spec: api.ProvisionClassSpec{
		Resources: []api.ProvisionResource{
			{ID: "machines", ForEach: []map[string]string{{"m": "${schema.spec.chalkos.members}"}}, Template: js(t, map[string]any{
				"apiVersion": "fleet.chalkos.dev/v1alpha1", "kind": "Machine",
				"metadata": map[string]any{"name": "${m.name}"},
				"spec":     map[string]any{"clusterRef": map[string]any{"name": "${schema.spec.chalkos.cluster}"}},
			})},
			{ID: "maintenance", ForEach: []map[string]string{{"m": approved}}, Template: js(t, map[string]any{
				"apiVersion": "test.chalkos.dev/v1", "kind": "Gadget",
				"metadata": map[string]any{"name": "${m.metadata.name}"},
			})},
		}}}
	members := provision.Chalkos{Cluster: "prod", Pool: "workers", Members: []provision.Member{{Name: "w-a"}, {Name: "w-b"}}}
	for _, c := range []struct {
		reason string
		want   int
	}{{"Approved", 2}, {"Pending", 0}, {"", 0}} {
		t.Run("reason="+c.reason, func(t *testing.T) {
			var status map[string]map[string]any
			if c.reason != "" {
				status = map[string]map[string]any{"machines": {"conditions": []any{
					map[string]any{"type": "Disruption", "status": "True", "reason": c.reason}}}}
			}
			out := render(t, class, map[string]any{}, members, nil, status)
			if got := bytes.Count(out, []byte("kind: Gadget")); got != c.want {
				t.Errorf("%d Gadgets, want %d", got, c.want)
			}
		})
	}
}
```

The third case gives the Machines no status at all, as a surge has right after the loop applied
it. Predict the outcome of each case, then run the test. Change the constant `approved` until
all three pass.

```sh
nix develop -c go test ./pkg/provision -run TestActOnAnApproval
```

??? note "A hint"

    CEL's `.?` reads a field that may be missing, and `orValue` gives the value to use then.
    The class contract in the readings has the expression.

??? success "The failure and the filter that passes"

    ```text
    --- FAIL: TestActOnAnApproval (3.07s)
        --- FAIL: TestActOnAnApproval/reason=Pending (0.00s)
            approval_test.go:43: 2 Gadgets, want 0
        --- FAIL: TestActOnAnApproval/reason= (0.00s)
            approval_test.go:41: walk: pending [maintenance], not ready [], <nil>
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-controller/pkg/provision	3.110s
    FAIL
    ```

    With the reason `Pending`, the filter on the status makes an object for a node that nobody
    holds. With no status, the expression fails on the first Machine, and the whole resource is
    pending: an approved Machine beside a new surge would get no action either. This filter
    passes all three cases:

    ```go
    const approved = "${machines.filter(x, x.?status.?conditions.orValue([]).exists(c, c.type == 'Disruption' && c.reason == 'Approved'))}"
    ```

    With `x.status.?conditions` the first two cases pass and the third stays pending, because
    the missing field is `status` itself. Delete the file afterwards.

To see a request of a class on real machines, drain a host as
[Evacuate a host](../../guides/kubevirt.md#evacuate-a-host) in the KubeVirt guide describes. That
needs a kind cluster with KubeVirt, `/dev/kvm` and about 10 GiB of free memory.

## Next

[Chapter 7, Sharing a cluster with chalkctl](sharing-a-cluster-with-chalkctl.md), goes on from
chapter 6.

These pages go deeper:

- [Class contract](../../reference/class-contract.md) is the reference of these rules, for the
  day a class is written.
- [Provisioning](../provisioning.md) explains drift, object identity and the removal order,
  which decide what happens to a class's objects after they are applied.
- [Replacing and disrupting machines](../disruptions.md) covers both requests on Machines that
  no class made.
- [KubeVirt](../../guides/kubevirt.md) runs `kubevirt-node` and `service-lb` on kind.
