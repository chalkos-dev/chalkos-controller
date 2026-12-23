---
title: "Operations and maintenance jobs"
description: "Chapter 5 of the course: how a one-off request such as a rotation becomes an Operation, how its jobs share a cluster's Lease with the runs, where a rotation's finish waits and what the controller runs unasked"
---

# Operations and maintenance jobs

Chapter 5 of [the course](../index.md#the-course). It takes about 55 minutes: 20 for this page
and 35 for its readings. The homework is optional.

## The problem

A Cluster describes a state, and a [run](runs-and-the-lease.md) takes the nodes to it. Some work
is not a state. An operator rotates a CA once, revokes a node's certificates at one moment and
gives Alice a kubeconfig today. With chalkctl each of these is a command.
[Rotation and revocation](https://chalkos.dev/how-it-works/course/rotation-and-revocation/), a
deep dive of the chalkos course, follows those commands.

A controller has objects and no commands, and four things make a one-off request hard for it:

- A reconcile runs again and again. The request must run once.
- The request acts on the nodes that a run also changes. Two executors must not act on one
  cluster at the same time.
- A rotation is long. Its last phase can wait a year for old certificates to expire, and the
  cluster's runs cannot wait that long.
- A pod can die between a write to the secrets store and the delivery to the nodes. The second
  attempt must not begin a second rotation or move a cutoff.

Some work has nobody to ask for it at all. A node's certificate comes due, and a revocation that
the flavor could not take stays pending.

## The picture

- An Operation is one request on one cluster. Its `spec` names the cluster and sets exactly one
  of eight fields: `rotate`, `revoke`, `unrevoke`, `pruneRevoked`, `remove`, `renew`, `disrupt`
  or `run`. The API server refuses every later change of the request, apart from a rotation's
  `finishNow`.
- The split is the one of a run. `ops.Decide` is a pure function that answers `Start`, `Refresh`,
  `Wait`, `End` or `Nothing`. The work is a job in a goroutine, at most one for each Operation.
- A job takes the Lease of its cluster, the same one that a run takes. An Operation that wants
  the Lease goes ahead of the runs: the run stops at its next safe point and resumes afterwards.
  Among Operations, the oldest goes first.
- A job holds the Lease only while it acts. A rotation whose finish waits is `Paused` and holds
  nothing.
- A job records what must not happen twice before it does it. The store records a rotation, and
  the Operation's status records a cutoff.
- A maintenance job has no object. The Cluster reconciler starts one when a cluster needs no run.

<figure class="course-figure" id="fig-ops-rotation">
--8<-- "docs/concepts/course/figures/ops-rotation.svg"
<figcaption>The Operation site-cas-2026-12 rotates the Kubernetes CAs of the cluster site while a run delivers a config. The Operation alice-kubeconfig holds a kubeconfig that the old CA issued.</figcaption>
</figure>

Step through the rotation. Before each step, say who holds the Lease after it.

<div class="course-steps" data-figure="fig-ops-rotation" markdown>

1. An operator creates the Operation. `Decide` answers `Start`, and the phase is `Pending`. The
   job finds the Lease held by the run and ends. The reason turns `LeaseHeld`, and the
   controller tries again every half of `--run-lease-duration`, 30 seconds by default.
   { data-lit="ph-pending f-op lease" data-set="ph-pending=written lease=active" data-text="op-reason='Progressing: LeaseHeld'" }
2. The Cluster reconciler watches Operations too. `ops.Queued` names the oldest Operation that
   wants the Lease, and `runs.Decide` then answers `Stop` with the reason `OperationQueued`. The
   run ends its wave, saves its record as `Stopped` and releases the Lease.
   { data-lit="run f-run lease" data-set="run=staged lease=inactive" data-text="run-state='stopped at a safe point, between two waves' run-reason='Progressing: OperationQueued' lease-holder='holder: nobody'" }
3. The job takes the Lease as `controller/<pod>/site-cas-2026-12`. It writes `Running` and
   records an `OperationStarted` event. Then it takes the fencing token `site/52`, one above the
   run's, and runs the cluster's pending revocations, as every executor with a new token does.
   { data-lit="ph-pending ph-running f-op lease f-nodes nodes" data-set="ph-pending=inactive ph-running=active lease=active" data-text="op-reason='Progressing: Running' lease-holder='holder: job of site-cas-2026-12' nodes-fence='fence: site/52, of the job'" }
4. The job steps the rotation with the driver that `chalkctl rotate` uses. The begin generates
   the new CAs and saves the rotation in the store. From here the store says where the rotation
   is, and a pod that dies loses nothing. The accept phase gives every node the old and the new
   CAs to trust, and every node confirms it.
   { data-lit="f-store store f-nodes nodes" data-set="store=written nodes=staged" data-text="op-rot='rotation: accept, applied on every node' store-rot='rotation: site/cas, accept phase' nodes-trust='trust the old and the new Kubernetes CA'" }
5. Once every node accepts the new CA, the material `ca` issues from it. The Operation
   reconciler compares each tracked Operation's `status.materials` with the store. The condition
   `Stale` of `alice-kubeconfig` turns `True` with the reason `MaterialsChanged`, with an
   `OutputsStale` event. Its refresh wants the Lease and finds it held.
   { data-lit="store out lease" data-set="out=staged" data-text="store-ca='ca: issues from the new CA, trusts both' out-stale='Stale: True, MaterialsChanged' out-issuer='the refresh waits for the Lease of site'" }
6. The job goes on without a pause. The switch phase makes the nodes present certificates of the
   new CAs, and the refresh phase renews what the old ones issued. Then the driver asks the
   guards of the finish. The hook guard `podsTrustCA` answers `DENIED NEEDS_RESTART`: a
   workload's pods started before the accept and may trust the old CA alone. The guard `outputs`
   lists `alice-kubeconfig`.
   { data-lit="f-store store f-nodes nodes" data-set="nodes=trial" data-text="op-rot='rotation: refresh, applied on every node' op-guards='guards of the finish: podsTrustCA, outputs' store-rot='rotation: site/cas, refresh phase' nodes-trust='serve certificates of the new CAs, trust both'" }
7. The job ends, and the Operation is `Paused` with the reason `Guard`. Its status lists both
   guards and when they were asked, and it gets the events `OperationPaused` and `GuardWaiting`.
   The Lease is free. A rotation at its guards does not want it.
   { data-lit="ph-running ph-paused lease" data-set="ph-running=inactive ph-paused=staged lease=inactive" data-text="op-reason='Progressing: Guard' lease-holder='holder: nobody'" }
8. The refresh of `alice-kubeconfig` wants the Lease, so it goes before the run. Its job runs
   `k8s/kubeconfig` again with the same arguments, into the same Secret. The operation reads the
   store and calls no node, so it takes no token. `Stale` turns `False`, with an
   `OutputsRefreshed` event.
   { data-lit="out lease store" data-set="out=trusted lease=active" data-text="lease-holder='holder: job of alice-kubeconfig' out-stale='Stale: False, Current' out-issuer='client certificate: issued by the new CA'" }
9. No Operation wants the Lease now, so the run resumes under the token `site/53`. A minute
   after the guards were asked, the rotation wants the Lease again. The run stops at its next
   safe point, and a job takes `site/54` and asks the guards. `outputs` has passed, and
   `podsTrustCA` still denies. This repeats every minute. The flavor expects the guard to pass
   within 30 minutes of the refresh. After that the reason is `GuardOverdue`.
   { data-lit="ph-paused run f-run lease nodes" data-set="run=active lease=active" data-text="op-guards='guards of the finish: podsTrustCA' lease-holder='holder: the run of site, between two asks' run-state='delivers on, a wave between two asks' run-reason='Progressing: Resume' nodes-fence='fence: site/54, and two more with every ask'" }
10. The workload's owner restarts its pods. At the next ask no guard holds. The driver saves
    the finish, every node drops the old CAs from its trust and the store ends the rotation.
    The Operation is `Succeeded`, with the events `OperationSucceeded` and `GuardPassed`.
    { data-lit="ph-paused ph-succeeded f-op f-store store f-nodes nodes lease run" data-set="ph-paused=inactive ph-succeeded=blessed store=trusted nodes=blessed lease=active run=staged" data-text="op-reason='Progressing: Succeeded' op-rot='rotation: finished' op-guards='guards of the finish: none holds' lease-holder='holder: job of site-cas-2026-12' store-rot='rotation: none' store-ca='ca: issues from the new CA, trusts the new CA' nodes-trust='trust the new Kubernetes CA' nodes-fence='fence: the token of the last job' run-state='stopped at a safe point, between two waves' run-reason='Progressing: OperationQueued'" }
11. The finish changed what `ca` trusts, so `alice-kubeconfig` is stale once more. The
    controller refreshes it again, and the rotation does not wait for that. Then the run resumes
    and delivers to the last nodes.
    { data-lit="out run f-run lease" data-set="out=trusted run=active lease=active" data-text="out-stale='Stale: False, Current' out-issuer='client certificate: issued by the new CA, trusts it alone' lease-holder='holder: the run of site' run-state='delivers to the last nodes' run-reason='Progressing: Resume'" }

</div>

The rotation took the Lease for minutes and waited without it. The job of step 3 can die at any
point. The next job finds the rotation in the store and continues it, so it begins no second one.

### One function decides and one function runs

The Operation reconciler builds an `ops.State` at every reconcile, and `Decide` answers in a
fixed order. An ended Operation stays as it is, unless its outputs are stale. An active job goes
on. A paused cluster starts nothing. A rotation waits for an older Operation of its target, for
another rotation in the store, or at its guards. A failed attempt waits for `--run-retry`. An
older Operation that wants the Lease goes first. Only then does the Operation start.

The kind chooses the job's function:

```go title="pkg/ops/execute.go"
--8<-- "pkg/ops/execute.go:kinds"
```

Each function returns an outcome and an error, and the kind of error decides what follows. An
`*ops.Refused` error ends the Operation `Failed`. A function returns it before it changes
anything: the images declare no such target, the name is no node or the nodes renew their
certificates themselves. Every other error sets `Paused` with the reason `RetryWait`, and the
same Operation starts again after `--run-retry`. A flavor operation is the exception. Once its
steps have started, every failure ends it `Failed`, because a hook that writes may have run.

### Who wants the Lease

One function says which Operations queue for a cluster:

```go title="pkg/ops/ops.go"
--8<-- "pkg/ops/ops.go:wants"
```

`Decide` uses it to put an Operation behind every older one that wants the Lease.
`ops.Queued` uses it for the Cluster reconciler, which stops a run and starts none while it
names an Operation. A rotation at its guards and an Operation in `RetryWait` do not want the
Lease, so they block nobody while they wait.

### What a job records before it acts

Five functions run every kind of Operation, and two maintenance jobs run without one. Select a
job below to see what it takes, what it writes and what keeps a second attempt from doing harm.

<figure class="course-figure" id="fig-ops-kinds">
--8<-- "docs/concepts/course/figures/ops-kinds.svg"
<figcaption>The jobs that the controller runs on a cluster besides its runs. Every one of them holds the cluster's Lease while it acts.</figcaption>
</figure>

<div class="course-explore" data-figure="fig-ops-kinds" markdown>

Rotate { data-part="rotate" data-lit="lease fence pending store nodes status cluster" }
:   Steps a rotation from its begin to its guards, and later through its finish. The store
    records each phase before the nodes get it, so a second job continues where the first one
    ended. The job refuses what fails before the begin. After the begin the controller retries
    every failure, because a rotation that the store records has to reach its end.
    `status.rotation` mirrors the store.

Lists { data-part="lists" data-lit="lease fence pending store nodes status cluster" }
:   Changes the signed lists of revoked and retired names, lets the flavor take its part, and
    pushes the lists to every node. A revoke writes its cutoff to `status.revocation` before it
    writes the store. A resumed job uses that cutoff, so a certificate issued between two
    attempts stays valid. A removal first runs the flavor's remove phase under a run ID made
    from the Operation's UID, so a node does not repeat an action that already answered. The
    controller retries a prune while a revocation is pending.

Renew { data-part="renew" data-lit="lease fence pending store nodes status cluster" }
:   Issues a new node certificate for each named node and delivers it. `status.renewed` lists
    the nodes that are done, and a resumed job skips them. A node that fails does not stop the
    others. The job refuses a cluster whose nodes renew their certificates themselves, as the
    Kubernetes flavor's do.

Run { data-part="run" data-lit="lease store status secret" }
:   Runs an operation that the cluster's flavor declares in its image, such as `k8s/kubeconfig`.
    The job refuses an output that the Operation maps nowhere and a credential that would go to
    the status. It takes a token only when a step's hook writes. An output Secret has the type
    `fleet.chalkos.dev/operation-output` and the Operation as its owner. An operation that
    declares `derivesFrom` records the versions of its materials in `status.materials`. The
    controller retries its refresh, because such an operation only reads.

Disrupt { data-part="disrupt" data-lit="lease fence pending nodes status machine cluster" }
:   Holds one node for an interruption that its infrastructure asks for, and releases it when
    the node is back. The controller creates the Operation for a Machine's request. The job is a
    run of the engine whose record is in `status.disruption`, so a restart resumes it.
    [Provisioning machines](provisioning-machines.md) follows one.

revocations { data-part="m-revocations" data-lit="lease fence pending store nodes cluster" }
:   A maintenance job. It takes a token over every node and tries the pending revocations again.
    Every run and every Operation that takes a token does the same first, so the job only runs
    on a cluster where nothing else does.

renew { data-part="m-renew" data-lit="lease fence store nodes cluster" }
:   A maintenance job. It renews the node certificates that are due, two thirds into their
    lifetime, on the unlocked nodes that the controller reaches. It leaves alone a cluster whose
    nodes renew their certificates themselves.

</div>

### Where a finish waits

A guard is a reason not to drop the old value yet. The driver asks the guards after the refresh
phase, and the job ends when one holds. From then on `Decide` reads the guards from the
Operation's status:

```go title="pkg/ops/decide.go"
--8<-- "pkg/ops/decide.go:held"
```

`spec.rotate.finishNow` passes the guards that are `overridable`. A guard that protects data is
not, such as the Kubernetes flavor's `encryptedCurrent`. The Outputs guard passes as soon as
every Operation that it lists is current or deleted. For the guards that remain, `Decide`
answers `Wait`: until the `until` of a Time guard, and for a minute after the last ask otherwise.
Then the Operation queues again, and a job asks.

Without the Outputs guard, the finish of the example would drop the CA that issued Alice's client
certificate. An output goes stale twice in a rotation: when the accept phase is applied, and at
the finish.

### Jobs that nobody asks for

`runs.Decide` reaches the maintenance jobs last. An Operation that wants the Lease, a pause, an
unfinished run, an upgrade, a delivery and a bring-up all come first. Then the job `revocations`
starts if the store lists a pending revocation, at most once every `--run-retry`. Otherwise the
job `renew` starts if a node's certificate is due. Neither job saves a run record. The
Cluster's `Progressing` condition names them with the reasons `PendingRevocations` and
`CertificatesDue`. The time of the last job of each kind lives in the pod's memory, so the
pending revocations run again at once after a restart.

The controller also creates Operations itself: a `remove` when a Machine is deleted, and a
`disrupt` for a Machine's request. It deletes those `--operation-history` after they ended, 7
days by default. Every other Operation stays until somebody deletes it.

## Read

Read these sections in this order. They take about 35 minutes. Each one comes with something to
look for.

1. [Asking for an Operation](../operations.md#asking-for-an-operation), with its phases, status
   and events, 5 minutes. Look for the two phases in which an Operation holds nothing.
2. [How Operations and runs share a cluster](../operations.md#how-operations-and-runs-share-a-cluster),
   3 minutes. Look for what a paused cluster does to a job that already runs.
3. [Rotations](../operations.md#rotations) and then [Finish guards](../finish-guards.md), the
   whole page, 7 minutes. Look for what `finishNow` stops from working.
4. [Stale outputs](../stale-outputs.md), the whole page, 4 minutes. Look for the output that
   the controller cannot refresh, and what the rotation does about it.
5. [Revoking, retiring, unrevoking and pruning](../operations.md#revoking-retiring-unrevoking-and-pruning),
   4 minutes. Look for what a cutoff does not reach.
6. [Removing a node](../operations.md#removing-a-node),
   [Disrupting a node](../operations.md#disrupting-a-node) and
   [Renewing node certificates](../operations.md#renewing-node-certificates), 7 minutes. Look for
   who creates each of the three Operations.
7. [Flavor operations](../operations.md#flavor-operations), 2 minutes. Look for where a
   credential may go and where it may not.
8. [Maintenance jobs](../maintenance-jobs.md), the whole page, 3 minutes. Look for the node
   whose due certificate the job does not renew.

## In the code

| Mechanism | Code |
| --- | --- |
| The kinds, who wants the Lease, the queue of a cluster and the history | `pkg/ops/ops.go` |
| What to do about an Operation, as a pure function of its state | `pkg/ops/decide.go` |
| The choice of a kind's function | `pkg/ops/execute.go` |
| The job's environment, its token and the refusal that fails an Operation | `pkg/ops/env.go` |
| A rotation, stepped to its guards and through its finish | `pkg/ops/rotate.go` |
| The revocation lists and the removal of a node | `pkg/ops/lists.go` |
| The renewal of node certificates | `pkg/ops/renew.go` |
| A flavor operation, its outputs and its refresh | `pkg/ops/run.go` |
| The `Stale` condition and the outputs that a rotation's guard lists | `pkg/ops/stale.go` |
| The hold of a node for a disruption | `pkg/ops/disrupt.go` |
| The reconciler, the Lease around a job, the status and the Events | `pkg/controllers/operation.go` |
| When a maintenance job starts, and the two jobs | `pkg/runs/decide.go`, `pkg/runs/execute.go` |
| Who may create which kind of Operation | `config/policy/operations.yaml` |
| The driver of a rotation, its guards and the Outputs guard | `pkg/sdk/rotation` in chalkos |
| A change of the lists: token, write, flavor entry, push and pending revocations | `pkg/sdk/revocation` in chalkos |
| A flavor operation's steps and the versions of its materials | `pkg/sdk/operation` in chalkos |

`pkg/ops` uses no Kubernetes client. The reconciler gives each job functions to read and write
with, so the tests of the package run a job against simulated nodes and a store in memory.

## Check yourself

Answer each question before you open it.

??? question "The pod dies while a rotation is in its switch phase. What does the next pod do with the Operation, and how does it know not to begin another rotation?"

    The Operation's status still says `Running`, and no job is active, so `Decide` answers
    `Start`. The store records a rotation of the Operation's target, so the job continues it:
    it steps with `Begin` unset. The driver reads the phase from the store, delivers the switch
    phase to the nodes that have not confirmed it, and goes on. The dead pod's Lease lapses
    after `--run-lease-duration`, and the new job waits for that with the reason `LeaseHeld`.

??? question "A revoke of node2 writes the store and then fails to reach node3. Five minutes later the controller tries again. node2 was reinstalled in between and has a new certificate. Does the second attempt revoke that one?"

    No. The first attempt wrote the cutoff to `status.revocation` before it wrote the store.
    The second attempt finds the cutoff in the status and uses it, so the store does not
    change. The new certificate was issued after the cutoff and stays valid. A cutoff taken
    from the clock of the second attempt would have revoked it.

??? question "A rotation of `site/cas` waits at `podsTrustCA`. An operator creates an Operation that revokes node2. Does the revoke wait for the rotation?"

    No. A rotation at its guards is `Paused` with the reason `Guard`, and `Wants` returns false
    for it. The revoke is the oldest Operation that wants the Lease, so it starts. The rotation
    queues again a minute after its guards were last asked. It is the older of the two, so it
    waits only while the revoke's job holds the Lease. A second rotation is another matter: it
    waits with the reason `RotationRuns` until the store records none.

??? question "An operator sets `finishNow` on a rotation of `encryptionKey` that waits at the guard `encryptedCurrent`. Does the rotation finish?"

    No. `finishNow` passes the guards marked `overridable`, and `encryptedCurrent` is not:
    without the old key, etcd could not read the objects that the old key encrypted. The
    Operation stays `Paused`, and its message does not offer `finishNow`. The field stays set
    all the same, because the API server refuses to unset it.

??? question "An operator creates a `renew` Operation with `all: true` on a cluster of the Kubernetes flavor. What happens?"

    The Operation ends `Failed`. The cluster's images share the node issuer with the control
    planes, which renew the cluster's node certificates themselves. `Renew` returns a
    `*ops.Refused` error before it takes a token, so no node is called. The maintenance job
    `renew` leaves such a cluster alone for the same reason.

## Homework

Each exercise stands alone. They need a checkout of chalkos-controller and Nix, and no cluster.
The second one uses the API server of the test environment, which the development shell
provides. Undo each change before you go on.

### Observe: where a rotation's first job ends

About 10 minutes. `TestRotateTheCAWaitsAtItsGuard` rotates the cluster CA of two simulated nodes
with two jobs. The second job has `finishNow`. Write down the phases that each job runs and the
guard between them. Then let the job print its lines: add `Say` to the environment in `newLab`,
in `pkg/ops/lab_test.go`.

```go
		Poll: time.Second, Timeout: time.Minute, Say: t.Logf}
```

Print the first job's outcome in `pkg/ops/rotate_test.go`, above the line
`g := out.Rotation.Guards`:

```go
		t.Logf("the first job ended %s (%s): %s", out.Phase, out.Reason, out.Message)
```

```sh
nix develop -c go test ./pkg/ops -run TestRotateTheCAWaitsAtItsGuard -v
```

??? success "The lines"

    ```text
    === RUN   TestRotateTheCAWaitsAtItsGuard
        env.go:141: lab/ca: the accept phase
        env.go:141:   n1 trusts the 2 cluster CAs and the 1 node issuer of the secrets
        env.go:141:   n2 trusts the 2 cluster CAs and the 1 node issuer of the secrets
        env.go:141: lab/ca: every node applied the accept phase
        env.go:141: lab/ca: the switch phase
        env.go:141:   no node renews node certificates itself; nothing to deliver
        env.go:141: lab/ca: every node applied the switch phase
        env.go:141: lab/ca: the refresh phase
        env.go:141:   n1 serves a certificate of the new node issuer
        env.go:141:   n2 serves a certificate of the new node issuer
        env.go:141: lab/ca: every node applied the refresh phase
        rotate_test.go:56: the first job ended Paused (Guard): the finish waits for 1 guard: clientCertificates; set spec.rotate.finishNow to finish now
        env.go:141: lab/ca: the finish phase
        env.go:141:   n1 trusts the 1 cluster CA and the 1 node issuer of the secrets
        env.go:141:   n2 trusts the 1 cluster CA and the 1 node issuer of the secrets
        env.go:141: lab/ca: every node applied the finish phase
    --- PASS: TestRotateTheCAWaitsAtItsGuard (0.03s)
    ```

    The first job runs three phases without a pause and ends at the guard
    `clientCertificates`, a Time guard that would hold for a year. The second job runs the
    finish alone. It prints no accept phase, because the store records the rotation and the
    job continues it.

### Observe: the events of a refresh around a rotation

About 15 minutes. `TestStaleOutputsAreRefreshedAroundARotation` runs the real reconcilers
against the test API server. `cred` is a flavor operation whose output derives from the
material `fixtureCA`, and `c-fixture` rotates that material. Write down the events that you
expect on each of the two Operations, in order. Then create `pkg/controllers/events_log_test.go`:

```go
package controllers_test

import (
	"slices"
	"testing"

	eventsv1 "k8s.io/api/events/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// logEvents prints the events of the namespace ns, oldest first.
func logEvents(t *testing.T, ns string) {
	var list eventsv1.EventList
	if err := k8sClient.List(t.Context(), &list, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(list.Items, func(a, b eventsv1.Event) int { return a.EventTime.Compare(b.EventTime.Time) })
	for _, e := range list.Items {
		t.Logf("%s %s: %s", e.Regarding.Name, e.Reason, e.Note)
	}
}
```

Call `logEvents(t, ns)` as the last line of the test, in `pkg/controllers/operation_test.go`.

```sh
nix develop -c go test ./pkg/controllers -run TestStaleOutputsAreRefreshedAroundARotation -v
```

??? success "The events"

    The fingerprints differ from run to run.

    ```text
    cred OperationStarted: run fixture/credential on c: took the cluster's Lease
    cred OperationSucceeded: run fixture/credential on c: ran fixture/credential
    c-fixture OperationStarted: rotate c/fixtureCA: took the cluster's Lease
    cred OutputsStale: fixtureCA issues from sha256:4acd3fba4393 and trusts sha256:4acd3fba4393, sha256:f69135a2bae7 now (rotation c/fixtureCA); the outputs were issued by sha256:f69135a2bae7; the controller runs fixture/credential again
    c-fixture OperationPaused: rotate c/fixtureCA: the finish waits for 1 guard: outputs; set spec.rotate.finishNow to finish now
    c-fixture GuardWaiting: the finish waits for outputs
    cred OutputsRefreshed: ran fixture/credential again for its stale outputs; fixtureCA issued by sha256:4acd3fba4393
    c-fixture OperationStarted: rotate c/fixtureCA: took the cluster's Lease
    cred OutputsStale: fixtureCA issues from sha256:4acd3fba4393 and trusts sha256:4acd3fba4393 now (rotation c/fixtureCA); the outputs were issued by sha256:4acd3fba4393; the controller runs fixture/credential again
    c-fixture OperationSucceeded: rotate c/fixtureCA: rotation c/fixtureCA is finished: every holder has the new value only.
    c-fixture GuardPassed: outputs passed
    cred OutputsRefreshed: ran fixture/credential again for its stale outputs; fixtureCA issued by sha256:4acd3fba4393
    ```

    The output goes stale while the rotation's first job still runs, and its refresh waits for
    the Lease until that job has ended at the guard. The rotation starts again right after the
    refresh, with no minute of waiting, because its only guard is the Outputs guard. The second
    `OutputsStale` names one trusted value where the first names two: the finish changed the
    trust and not the issuer.

### Read: does a revoke wait behind a rotation at its guards?

About 10 minutes. Read `Wants` in `pkg/ops/ops.go` and `Decide` in `pkg/ops/decide.go`. Then
add this row to the table of `TestDecide` in `pkg/ops/decide_test.go`, above the row
`"a younger Operation waits"`. It claims that a new revoke waits for an older rotation that is
at its guards. Predict whether the test passes, and the decision if it does not.

```go
		{"behind a rotation at its guards", ops.State{Op: opOf("revoke-n1", 0, "", ""), Others: []ops.Op{atGuards(rotateOp("older-ca", -60, "ca"))}}, ops.Nothing, v1.OperationPending, ops.ReasonQueued, "Operation older-ca goes first", false},
```

```sh
nix develop -c go test ./pkg/ops -run TestDecide
```

??? success "The decision"

    ```text
    --- FAIL: TestDecide (0.00s)
        --- FAIL: TestDecide/behind_a_rotation_at_its_guards (0.00s)
            decide_test.go:78: Decide = {Action:Start Phase:Pending Reason:Queued Message:waiting for the Lease of prod After:0s Begin:false Stale: StaleMessage:}
    ```

    The row is wrong, and the revoke starts. `firstBefore` only counts the older Operations
    for which `Wants` is true, and a `Paused` Operation is none of them. A rotation can wait a
    year at a Time guard, and a revoke that waited behind it would be of no use.

### Change: record the cutoff after the write

About 10 minutes. In `Lists`, in `pkg/ops/lists.go`, the call of `env.progress(out)` stands
before the call of `ch.Lists`, which writes the store. Move its three lines below the `if`
statement that holds the call of `ch.Lists`. Predict which test fails, and what a pod's death
between the two calls would now cost.

```sh
nix develop -c go test ./pkg/ops
```

??? success "The test"

    ```text
    --- FAIL: TestRevokeRecordsFirstAndWritesOnce (0.01s)
        lists_test.go:44: the cutoff was recorded after 1 writes of the store
    ```

    With the new order, a pod that dies between the two calls leaves a cutoff in the store and
    none in the Operation. The next job takes it for a first attempt and computes a cutoff from
    its own clock, which is later. The store's cutoff moves, and a certificate that the node
    got in between is revoked with the old ones.

## Next

[Provisioning machines](provisioning-machines.md) shows where the `remove` and `disrupt`
Operations of this chapter come from: a class's graph of resources creates the machines, and
the controller replaces and disrupts them.

To go deeper into this chapter's topics:

- [Finish guards](../finish-guards.md) and [Stale outputs](../stale-outputs.md) describe every
  guard and every reason of the `Stale` condition.
- [Conditions](../../reference/conditions.md#operation-progressing) and
  [Events](../../reference/events.md#operation) list each reason and event of an Operation.
- [Access](../access.md#who-may-run-what) shows how RBAC grants each kind of Operation by itself.
- [Rotation and revocation](https://chalkos.dev/how-it-works/course/rotation-and-revocation/),
  in the chalkos course, shows what each phase of a rotation changes on a node.
- [Rotate the Kubernetes CAs and keys](https://k8s.chalkos.dev/k8s/rotate-kubernetes-cas/), on
  the site of chalkos-k8s, describes the rotations and guards that this chapter's example uses.
