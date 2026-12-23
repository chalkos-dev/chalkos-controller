---
title: "Provisioning machines"
description: "Chapter 6 of the course: how a class's graph of resources becomes machines, how members leave in order, and how a machine is replaced or held while its infrastructure interrupts it"
---

# Provisioning machines

Chapter 6 of [the course](../index.md#the-course). It takes about 55 minutes: 20 for this page
and 35 for its readings. The homework is optional.

## The problem

Until now every Machine had an address that someone wrote down. On a virtualisation platform or a
cloud nobody knows an address before the machine exists, and three things go wrong without a
mechanism of their own:

- The controller would need code for every platform: KubeVirt today, another API tomorrow.
- A pool that grows needs a disk, a machine and a Machine object for each new node, made in the
  right order and removed in the reverse one. A machine that goes before its node has left the
  cluster takes an etcd member or running pods with it.
- Infrastructure takes machines away. A host drains, or a server needs new firmware. If it does
  not ask the cluster first, the node goes down with no quorum check and no drain.

The controller solves the first with a graph that a platform admin writes, the second with members
that it names itself, and the third with two requests that a Machine carries.

## The picture

- A ProvisionClass is a graph of resources that a platform admin writes. A `template` is an
  object the controller applies, an `externalRef` is one it reads, and CEL expressions in `${…}`
  connect them.
- A Provision names a class, its values and, for a pool, the `replicas`. The controller names
  the members, and the class makes one Machine for each.
- KRO's engine, linked into the controller, renders the graph. The controller walks it in
  dependency order: it applies what resolves and leaves alone what waits for data.
- A Machine that the graph makes is installed and joined like any other, as in
  [Reading, installing and trusting nodes](reading-installing-and-trusting-nodes.md).
- A member leaves in order: its Machine first, then what its node ran on.
- A replace request brings a new member before the old one leaves. A disrupt request holds the
  node with the flavor's reboot steps before the infrastructure touches it.

<figure class="course-figure" id="fig-provision-graph">
--8<-- "docs/concepts/course/figures/provision-graph.svg"
<figcaption>The Provision of a worker pool, its class's graph and the objects of one
member.</figcaption>
</figure>

Step through a Provision's first minutes. Before each step, say which resource of the graph can
resolve now.

<div class="course-steps" data-figure="fig-provision-graph" markdown>

1. A platform admin applies the class `kubevirt-node` and the ClusterRole that grants its kinds.
   The class reconciler compiles the graph against the API server's discovery and holds it to the
   controller's rules. The class turns `Ready=True` with the reason `Compiled`, and its status
   lists `Machine` as its output. `machines` reads `vmis` and `launchers`, so it comes after them
   in every walk.
   { data-lit="r-vms r-vmis r-launchers r-machines f-deps" }
2. An operator applies the Provision `prod-workers` with `replicas: 1`. The Provision reconciler
   decides the members before anything else. One replica is missing, so `Members` adds
   `prod-workers-64jb9` in the state `Pending`. The reconciler writes the list to the status
   before it makes an object, so that no later pass picks another name for the same replica.
   { data-set="provision=written" data-text="p-member=prod-workers-64jb9 p-state='Pending: no Machine yet'" }
3. `Instance` builds what the graph reads under `schema`: the Provision's values over the class's
   defaults, and under `schema.spec.chalkos` the cluster `prod`, the pool `workers` and the
   member. The engine renders the graph for it, and `WalkGraph` takes the resources in dependency
   order. `vms` reads nothing but `schema`. The loop applies its VirtualMachine with server-side
   apply and labels it with the Provision's name.
   { data-lit="f-render f-apply-vm" data-set="r-vms=active o-vm=written" data-text="r-vms-note='rendered: 1 VirtualMachine' o-vm-name=prod-workers-64jb9 o-vm-note='applied, not started yet'" }
4. The same pass reads the two externalRefs by their label selectors and finds nothing. The
   expression for the Machine's `spec.address` takes the first running launcher pod of the
   member, and there is none. `machines` is pending: the loop makes none of its objects and
   removes none. The pass ends with the inventory and the condition `Ready=False`, reason
   `Pending`. The controller evaluates the Provision again within 10 seconds.
   { data-lit="f-read f-deps" data-set="r-vmis=active r-launchers=active r-machines=written" data-text="r-vmis-note='read: no objects' r-launchers-note='read: no objects' r-machines-note='pending: no address yet' p-ready='False, Pending' p-ready-msg='waiting for machines' p-inv=VirtualMachine" }
5. KubeVirt starts the VM. It makes a VirtualMachineInstance and a virt-launcher pod, and the pod
   gets the address 10.200.0.22. The controller watches the kinds a class reads, so the pod's
   change evaluates the Provision at once. Now `machines` resolves, and the loop applies the
   Machine with the address, the cluster, the pool and the fact `rootDisk`. The new Machine
   triggers the next pass, in which the member turns `Joining`.
   { data-lit="f-kubevirt f-read f-apply-machine" data-set="o-vm=active o-vmi=active o-pod=active r-machines=active o-machine=written node=staged" data-text="o-vm-note='runs' o-vmi-name=prod-workers-64jb9 o-vmi-note='made by KubeVirt, runs' o-pod-name='Running, podIP 10.200.0.22' o-pod-note='made by KubeVirt' r-vmis-note='read: 1 VMI' r-launchers-note='read: 1 Pod' r-machines-note='rendered: 1 Machine' o-machine-name=prod-workers-64jb9 o-machine-note='address 10.200.0.22, phase Pending' node-state='boots the image into maintenance mode' p-state='Joining: its Machine exists' p-ready='False, Joining' p-ready-msg='0 of 1 members run' p-inv-2=Machine" }
6. From here the Machine is one like any other. The Machine reconciler finds chalkd in
   maintenance mode at the address and installs the node with the pool's image and config. The
   pool's node template reads the fact that the class set, `${machine.spec.facts.rootDisk}`, for
   the system disk. Once chalkd answers in normal mode, the Machine's phase is `Running`, and so
   is the member. The Provision is `Ready=True` with the reason `Provisioned`.
   { data-lit="f-install" data-set="o-machine=active node=active provision=active" data-text="o-machine-note='address 10.200.0.22, phase Running' node-state='installed: chalkd answers in normal mode' p-state=Running p-ready='True, Provisioned' p-ready-msg='every member runs'" }
7. The cluster's bring-up joins the node to the flavor's cluster. When the flavor reports the node
   as joined, the run sets the condition `Joined=True` on the Machine. A first provisioning waits
   for nothing after `Running`. A replacement waits for `Joined`.
   { data-lit="f-install" data-set="o-machine=blessed node=blessed provision=blessed" data-text="o-machine-note='phase Running, Joined=True' node-state='joined the cluster prod'" }
8. Later passes write nothing. For each object the loop compares the hash of what the graph
   rendered, the uid and the generation it recorded and the fields it applies with the live
   object, and retains it. A label that someone removed comes back on the next pass, a minute
   later at most by default.
   { data-lit="r-vms r-machines o-vm o-machine" }

</div>

### The graph has edges that the class does not draw

The resource that makes the Machines shows the whole contract in a few lines:

```yaml title="examples/kubevirt/classes/kubevirt-node.yaml"
--8<-- "examples/kubevirt/classes/kubevirt-node.yaml:machines"
```

It iterates `schema.spec.chalkos.members` and names each Machine `${m.name}`. The controller
refuses a class that does otherwise, because it must know which Machine belongs to which
member. The expressions read `launchers` and `vmis`, and those two reads are the graph's edges.
No expression reads `vms`. The edge from a VirtualMachine to its launcher pod runs through
KubeVirt, outside the graph, and `pending` is how the walk waits for it. A pending resource keeps
its objects, so a pod that is briefly missing removes no Machine.

The annotation is the class's half of a replacement.
[The class contract](the-class-contract.md) takes the rules of such a class one by one.

### The loop writes only what it can prove is its own

The inventory in the Provision's status records each applied object with the uid the API server
gave it, and the loop sends that uid with each later write and with the delete. An object that
took the name of one the Provision made is left alone, whatever labels it carries, and the
Provision reports `Conflict`.

A Machine is the one kind that the loop never makes again. Its name is retired with it, so its
member turns `Removing` and the replica count adds a member under a new name.

### A member leaves in tiers

`Members` moves the list one step closer to `replicas` on every pass. Scaling down takes the
members that carry a replace request first, then those that do not run, newest first, then the
newest. A member in the state `Removing` is left out of `schema.spec.chalkos.members`, so the
graph stops rendering its objects, and the loop removes what left the graph:

```go title="pkg/provision/remove.go"
--8<-- "pkg/provision/remove.go:tiers"
```

A Machine's finalizer creates the Operation `<machine>-remove`, which runs the cluster's remove
phase: it drains the node and retires its name. That phase needs the VM, so Machines form the
first tier, and the loop starts a tier only once the one before is gone. The other objects go by
their wave in the graph, readers before what they read. An Endpoint stays while its Cluster
exists and is not being deleted, because the config of the cluster's nodes holds its address.

### A replacement surges first

A replace request is an annotation on a Machine. A user writes `fleet.chalkos.dev/replace`, a
class renders `fleet.chalkos.dev/replace-requested`, and the value is the reason.

<figure class="course-figure" id="fig-provision-replace">
--8<-- "docs/concepts/course/figures/provision-replace.svg"
<figcaption>The pool before a host drain: one member, which runs and has joined.</figcaption>
</figure>

Step through a host drain. Before each step, count the machines that run.

<div class="course-steps" data-figure="fig-provision-replace" markdown>

1. An admin drains the host `chalkos-e2e-worker3`. The class gave the VM the eviction strategy
   `External`, so KubeVirt neither evicts nor migrates it. It records the drain in the VMI's
   `status.evacuationNodeName`. The class reads the VMIs, so the change renders the Provision
   again, and the Machine now carries the class's request.
   { data-lit="old-vm old-machine" data-set="old-vm=trial old-machine=written" data-text="old-vm-note='its host drains; KubeVirt waits' old-ann='replace-requested:' old-ann-2='evacuating from chalkos-e2e-worker3'" }
2. On the next pass `Members` finds the request and no surge. It adds the member
   `prod-workers-94255`, which `replaces` the old one, and copies the reason into the old
   member's `replaceReason`. From now on the replacement completes even if the request goes
   away. The surge does not count as a replica while the old member is active, so `replicas`
   stays 1.
   { data-lit="members" data-set="members=written" data-text="m-old-reason='replaceReason: evacuating…' m-new=prod-workers-94255 m-new-state='Pending, replaces …64jb9' old-cond='Replacement=True, Surging' m-ready='False, Pending'" }
3. The graph renders two members. The surge takes the path of the first figure: a VM on another
   host, a Machine, an install. Until the surge's pod has an address, `machines` is pending as a
   whole, and the old Machine stays as it is. The surge's member is `Running` once chalkd answers
   in normal mode. The old member stays, because a control plane that only runs is not yet an
   etcd voter.
   { data-lit="new-vm new-machine new-node" data-set="new-vm=active new-machine=active new-node=active" data-text="m-ready='False, Replacing' new-vm-name=prod-workers-94255 new-vm-note='runs on chalkos-e2e-worker2' new-machine-name=prod-workers-94255 new-machine-note='phase Running, not Joined yet' new-node='installed, not in the cluster yet' m-new-state='Running, replaces …64jb9'" }
4. The cluster's bring-up takes the Lease and joins the new node. The run sets `Joined=True` on
   the surge's Machine.
   { data-lit="cluster new-machine new-node" data-set="cluster=active new-machine=blessed new-node=blessed" data-text="c-run='a bring-up joins prod-workers-94255' new-machine-note='phase Running, Joined=True' new-node='runs pods in the cluster prod'" }
5. The next pass finds the surge running and joined, and turns the old member `Removing`. The
   graph no longer renders it. The loop deletes its Machine first, and the Machine's finalizer
   creates the Operation `prod-workers-64jb9-remove`, which drains the old node and retires its
   name. The old VM still runs, as the remove phase needs it.
   { data-lit="cluster old-machine old-node" data-set="old-machine=trial old-node=trial" data-text="m-old=Removing m-ready='False, Removing' old-cond='Replacement=True, Removing' old-cond-2='deleted, held by its finalizer' old-node='drained by the remove phase' c-run='Operation prod-workers-64jb9-remove'" }
6. With the Machine gone, the loop deletes the VM in the next tier, and KubeVirt lets the drain
   finish. The member is dropped from the list once nothing of the inventory is being removed.
   The surge is an ordinary member now.
   { data-lit="members old-vm" data-set="old-vm=absent old-machine=absent old-node=absent members=blessed cluster=inactive" data-text="m-old='gone with its objects' m-old-reason=' ' m-new-state=Running m-ready='True, Provisioned' c-run='no run and no Operation'" }

</div>

A Provision runs one surge at a time, so a second request waits. Three cases of `TestMembers`
state the order: a surge before anything is removed, removal at `Joined`, and none at `Running`.

```go title="pkg/provision/members_test.go"
--8<-- "pkg/provision/members_test.go:replace"
```

The controller records the same reason itself when a class renders a new address for an
installed node, as after a VM's restart: the Machine keeps its address, and its member is
replaced. A Machine that no Provision made has no member to surge, so a replace request on it
changes nothing.

### A disruption keeps the machine

A disrupt request is the annotation `fleet.chalkos.dev/disrupt`, or the class's
`fleet.chalkos.dev/disrupt-requested`. The machine stays, and its infrastructure interrupts it in
place. It works on every installed Machine, whether a Provision made it or not.

<figure class="course-figure" id="fig-provision-disrupt">
--8<-- "docs/concepts/course/figures/provision-disrupt.svg"
<figcaption>A worker before maintenance on its machine.</figcaption>
</figure>

Step through a hold for maintenance. Before each step, say who may touch the node now.

<div class="course-steps" data-figure="fig-provision-disrupt" markdown>

1. An operator annotates the Machine with `fleet.chalkos.dev/disrupt=e2e`. The Machine reconciler
   creates the Operation `prod-workers-94255-disrupt` and sets the condition `Disruption=True`
   with the reason `Pending`.
   { data-lit="machine f-create operation" data-set="machine=written operation=written" data-text="d-ann='fleet.chalkos.dev/disrupt: e2e' d-cond='Disruption=True, Pending' d-msg='the Operation waits for the Lease' d-op=prod-workers-94255-disrupt d-op-phase='Pending' d-lease='a run of the cluster holds the Lease'" }
2. The Operation queues for the cluster's Lease like any other. With the Lease, it starts an
   engine run of the kind `disrupt` for the one node. The engine holds the node with the flavor's
   `beforeReboot` gates and actions, which for a worker of chalkos-k8s is the drain.
   { data-lit="operation f-hold node" data-set="operation=active node=staged" data-text="d-msg='the Operation holds the node' d-op-phase='Running' d-lease='holds the Lease of the cluster' d-node='cordoned and drained' d-node-2='held, still running'" }
3. The node is held, so the engine hands it over. The Operation writes `Approved` to the Machine
   first and to its own status second. `Approved` is the only reason on which a class or an
   operator may act.
   { data-lit="f-write machine f-read infra" data-set="machine=active infra=active" data-text="d-cond='Disruption=True, Approved' d-msg='the infrastructure may interrupt it' d-infra='reads Approved and starts its work'" }
4. The infrastructure interrupts the node. It may keep the boot, as a live migration does, or
   reboot the node, as a firmware update does. The Operation waits and polls the request. After
   an hour by default it records the warning `DisruptionOverdue`, and it waits on.
   { data-lit="f-interrupt node infra" data-set="node=trial" data-text="d-node='interrupted' d-node-2='down or migrating' d-infra='works on the machine'" }
5. The work is done, and the request goes: the operator removes the annotation, or the class
   stops rendering it. The Operation sets `Returning` and waits until the node is healthy on any
   boot of the image it ran and passes the flavor's `ready` gates.
   { data-lit="machine operation node" data-set="machine=written infra=inactive" data-text="d-ann='no disrupt request' d-cond='Disruption=True, Returning' d-msg='waits for the node to be healthy' d-infra='done: the request is cleared' d-node='back' d-node-2='its ready gates are asked'" }
6. The engine runs the `afterReboot` actions, for chalkos-k8s the uncordon. The Operation
   succeeds, frees the Lease and sets `Disruption=False` with the reason `Done`.
   { data-lit="f-hold f-write machine node" data-set="node=blessed operation=blessed machine=blessed" data-text="d-cond='Disruption=False, Done' d-msg='the node came back and was released' d-op-phase='Succeeded' d-lease='the Lease is free' d-node='healthy and schedulable' d-node-2='runs pods'" }

</div>

The steps are those of a reboot in
[Upgrades, rollback and runs](https://chalkos.dev/how-it-works/course/upgrades-rollback-and-runs/),
with the reboot left to the infrastructure. A hold that a gate calls disruptive, such as the only
control plane of a cluster, needs `spec.rollout.allowDisruption`, as a run does.

The order of the two writes in step 3 is what makes a restart safe. A controller that stops
between them leaves a Machine that says `Approved` and an Operation that does not. The next
controller resumes the run from the Operation's status, finds the node held and the Machine
approved, and takes the approval as given. It holds no node twice and forgets no hand-over.

### Requests beside runs, pauses and the Lease

A surge joins through the cluster's bring-up and an old member leaves through an Operation, so
both take the Lease of [Runs and the Lease](runs-and-the-lease.md) in turn. An approved
disruption keeps the Lease, so no run reboots a second node meanwhile. A paused Provision surges
nothing and removes nothing. While the controller is down, every request waits. KubeVirt keeps
refusing the eviction, so the host's drain blocks until the replacement has joined.

## Read

Read these sections in this order. They take about 35 minutes. Each one comes with something to
look for.

1. [What a class is](../provisioning.md#what-a-class-is), 5 minutes. Look for the three rules
   that a class's graph must keep to compile.
2. [Provisions](../provisioning.md#provisions), with its parts on members, replacing and the
   removal order, 5 minutes. Look for what a Machine deleted by hand does to its member.
3. [Object identity](../provisioning.md#object-identity) and [Drift](../provisioning.md#drift),
   6 minutes. Skip the warning on upgrading. Look for the case in which removal stops at an
   object and goes no further.
4. [Where requests come from](../disruptions.md#where-requests-come-from) and
   [How a replacement runs](../disruptions.md#how-a-replacement-runs), 8 minutes. Look for why
   users and classes write different annotations.
5. [How a disruption runs](../disruptions.md#how-a-disruption-runs), 7 minutes. Look for the
   request that is approved with no Operation at all.
6. [How requests fit with pause, runs and the Lease](../disruptions.md#how-requests-fit-with-pause-runs-and-the-lease)
   and [While the controller is down](../disruptions.md#while-the-controller-is-down), 4 minutes.
   Look for the write that comes before an Operation's success.

## In the code

| Mechanism | Code |
| --- | --- |
| The kinds ProvisionClass and Provision, the annotations and the member states | `pkg/api/v1alpha1/provision_types.go` |
| The class as KRO's graph, with `schema.spec.chalkos` added | `pkg/provision/translate.go` |
| Compiling a class and checking the controller's rules | `pkg/provision/engine.go`, `pkg/provision/rules.go` |
| The Provision as the graph sees it: defaults, validation, members | `pkg/provision/instance.go` |
| The members: states, scaling, surges | `pkg/provision/members.go` |
| The walk in dependency order, pending and readiness | `pkg/provision/walk.go` |
| Applying and reading objects, the inventory, a kept address | `pkg/provision/loop.go` |
| Whose an object is, retain or update, drift | `pkg/provision/decide.go` |
| The removal in tiers, held Endpoints | `pkg/provision/remove.go`, `pkg/provision/kinds.go` |
| The reconcilers of classes and Provisions, the conditions and events | `pkg/controllers/provisionclass.go`, `pkg/controllers/provision.go` |
| The watches on the kinds a class reads | `pkg/controllers/refwatch.go` |
| The disrupt request on a Machine and its condition | `pkg/controllers/disruption.go` |
| The disrupt Operation: hold, hand-over, resume | `pkg/ops/disrupt.go` |
| The example classes and the objects they render | `examples/kubevirt/classes`, `pkg/provision/testdata` |

All of the controller's imports of KRO are in `pkg/provision`. `Members` and the decisions of
`decide.go` are pure functions, so their tests need no API server.

## Check yourself

Answer each question before you open it.

??? question "A pool has three replicas. Two of its Machines carry a replace request. How many machines run at the peak?"

    Four. `Members` handles the flagged members oldest first and adds a surge only while no
    other surge is live. The second member's Machine gets the condition `Replacement` with the
    reason `Requested` and the message `waits: <member> is being replaced`. Its surge is added in
    the pass that turns the first old member `Removing`.

??? question "A VM restarts, and its launcher pod gets a new address. The node was installed. What does the Machine's `spec.address` hold after the next pass?"

    The old address. The loop sees that the class renders another address for a Machine whose
    status shows an installed node, and applies the Machine with the address it has. It records
    `address changed from <old> to <new>` as the member's `replaceReason` and the warning
    `AddressChanged` on the Machine, and the next pass surges. Before the first install the new
    address is applied in place, since a node in maintenance mode holds nothing yet.

??? question "Someone deletes the VirtualMachine of a member and restores one of the same name from a backup, labels included. Does the Provision take it over?"

    No. The inventory's entry records the uid of the object the Provision made, and the restored
    object has another. A VirtualMachine may be made again after a deletion, so the loop also asks
    whether the Provision applied this one. The label says yes, and the managed fields say no:
    none belongs to the field manager `fleet.chalkos.dev/provision/<provision>`. The Provision
    reports `Conflict` with `it replaced the Provision's object of uid …`, and makes its own VM
    again once the copy is gone.

??? question "A `service-lb` Provision was deleted an hour ago and still exists. Why?"

    Its finalizer holds it until every object of its inventory is gone, and its Endpoint stays
    while its Cluster exists and is not being deleted. The `Ready` condition has the reason
    `Removing`, and its message ends with `Endpoint prod-api is part of Cluster prod's config;
    delete the Cluster first`. The Service is of a lower wave than the Endpoint that reads it, so
    it waits as well.

??? question "The controller stops right after it wrote `Approved` to a Machine. A firmware update runs, and the class clears its request. What does the new controller do with the node?"

    It waits for the node and releases it. The resumed Operation finds an unfinished run that may
    have left the node held, and no approval in its own status. It reads the Machine, finds
    `Approved`, and records the approval now. The hand-over then sees that the request is gone,
    sets `Returning`, and the engine waits until the node is healthy and passes its `ready`
    gates. It neither holds the node again nor cancels the disruption.

## Homework

Each exercise stands alone. They need a checkout of chalkos-controller and Nix, and no cluster.
Run the commands from the root of the checkout.

### Observe: a request on a pool that shrinks

About 10 minutes. A pool has the members `a` and `b`, which both run. `a` carries a replace
request, and `replicas` is 1. Write down what `Members` returns: is there a surge? Then add this
case to the table of `TestMembers` in `pkg/provision/members_test.go`, without a `want`, and run
the test. It needs no API server:

```go
{name: "mine", replicas: 1,
	have:     []api.ProvisionMember{member("a", api.MemberRunning), member("b", api.MemberRunning)},
	machines: map[string]provision.MachineState{"a": flagged("disk errors"), "b": running}},
```

```sh
nix develop -c go test ./pkg/provision -run TestMembers
```

??? success "The failure, which prints the answer"

    ```text
    --- FAIL: TestMembers (0.00s)
        --- FAIL: TestMembers/mine (0.00s)
            members_test.go:134: Members = [{Name:a State:Removing Replaces: ReplaceReason:} {Name:b State:Running Replaces: ReplaceReason:}]
                want      []
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-controller/pkg/provision	0.013s
    FAIL
    ```

    No surge. `Members` scales down before it handles requests, and the member to remove first is
    one that carries a request. `a` leaves without a replacement and without a `ReplaceReason`,
    and `b` is the one replica. Remove the case before you go on.

### Read: a drained host in a golden file

About 10 minutes. `TestExampleClasses` in `pkg/provision/classes_test.go` renders the example
classes with objects that the test hands to the externalRefs. Read its case
`kubevirt-node-evacuating` and the two Machines at the end of
`pkg/provision/testdata/kubevirt-node-evacuating.golden.yaml`. Answer three questions:

- Which input of the test makes `w-a` ask for a replacement, and where does the reason come from?
- Why does the Machine of `w-b` have `annotations: {}`?
- Does the VirtualMachine of `w-a` differ from that of `w-b` in anything but names?

??? success "The answers"

    The test hands the ref `vmis` the VMI of `w-a` with `status.evacuationNodeName` set to
    `kind-worker2`. The class's expression finds a VMI of the member's name with that field and
    renders `evacuating from kind-worker2`. For `w-b` the expression returns `omit()`, which
    leaves the key out, and the empty map is what remains of the template's `annotations`. The
    two VirtualMachines differ in names alone: the request is on the Machine, and the controller
    answers it with a new member, never with a change of the old VM.

### Change: drain the second host

About 10 minutes. In the same case, hand the VMI of `w-b` a drain as well. Change
`vmi("w-b", "kind-worker3", "")` to `vmi("w-b", "kind-worker3", "kind-worker3")`. Predict what
the class renders for `w-b` and what the controller does with two requests in one pool. Then run
the case. The test starts the API server of the test environment itself, which takes a few
seconds:

```sh
nix develop -c go test ./pkg/provision -run TestExampleClasses/kubevirt-node-evacuating
```

??? success "The end of the failure"

    The test fails, because its output no longer matches the golden file, and prints every object
    the class rendered. The last one is the Machine of `w-b`:

    ```text
                ---
                apiVersion: fleet.chalkos.dev/v1alpha1
                kind: Machine
                metadata:
                  annotations:
                    fleet.chalkos.dev/replace-requested: evacuating from kind-worker3
                  name: w-b
                spec:
                  address: 10.244.1.5
                  clusterRef:
                    name: prod
                  facts:
                    rootDisk: /dev/vda
                  poolRef:
                    name: workers
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-controller/pkg/provision	3.010s
    FAIL
    ```

    The class renders a request for each drained member, and has no say in the order. `Members`
    replaces `w-a` first, as the older member, and `w-b` waits until the surge of `w-a` has
    joined. Undo the change, and do not run the test with `-update`.

To watch a host drain replace a real VM, follow
[Evacuate a host](../../guides/kubevirt.md#evacuate-a-host) in the KubeVirt guide. That needs a
kind cluster with KubeVirt, `/dev/kvm` and about 12 GiB of free memory.

## Next

[Sharing a cluster with chalkctl](sharing-a-cluster-with-chalkctl.md) is chapter 7. It pauses a
cluster, releases it to chalkctl and takes it back.

To go deeper from here:

- [The class contract](the-class-contract.md) is the deep dive on what a class's author must
  keep: the annotations, the condition, the approval and the permissions.
- [KubeVirt](../../guides/kubevirt.md) runs both example classes on kind.
- [Class contract](../../reference/class-contract.md) is the reference of the same rules.
