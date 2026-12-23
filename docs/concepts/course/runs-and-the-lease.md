---
title: "Runs and the Lease"
description: "Chapter 3 of the course: when a drifting cluster starts a run, how the Lease and the nodes' fencing tokens keep a second executor out, and what a restarted controller resumes"
---

# Runs and the Lease

Chapter 3 of [the course](../index.md#the-course). It takes about 45 minutes: 15 for this page
and 30 for its readings. The homework is optional.

## The problem

[Upgrades, rollback and runs](https://chalkos.dev/how-it-works/course/upgrades-rollback-and-runs/),
a chapter of the chalkos course, ends with a run: chalkctl's engine takes a cluster's nodes to a
new image or config, wave by wave. An operator starts that run, watches it, and runs the command
again when it stops.

The controller has no operator. It starts the run itself, and three properties of a controller
make that hard:

- A reconcile is short and can run again at any time. A run takes minutes or hours and must not
  start twice.
- A pod can die at any point, even between the moment a node gets a config on trial and the
  moment the run confirms it.
- More than one executor can reach the nodes: a second replica, a pod that hangs and wakes
  later, or chalkctl on a laptop.

Without an answer to each, a restart leaves a cluster half delivered, or two executors change one
node at the same time.

## The picture

- A reconcile only decides. `runs.Decide` is a pure function from what the controller knows of a
  cluster to one of four actions: `Start`, `Stop`, `Wait` or `Nothing`. The run is a job in a
  goroutine of its own, at most one for each cluster.
- The job runs the engine that chalkctl runs. The controller gives it an environment: the nodes,
  the cluster's documents and secrets, a store for the run record, a Lease and the executor's
  name, `controller/<pod>`.
- Three guards keep a second executor out, each in another place. The cluster's Lease, in
  Kubernetes, says who may run. The fencing token, on each node, says whose calls the node
  accepts. The record's version, in the Cluster's status, says whose saves count.
- The run record in the Cluster's `status.run` is all that a run remembers. A pod holds nothing
  that a resume needs.
- A run belongs to a target: a digest of every node's desired image, desired config and lock. The
  controller resumes a run only while the cluster's target is still the run's.

<figure class="course-figure" id="fig-runs-executors">
--8<-- "docs/concepts/course/figures/runs-executors.svg"
<figcaption>The cluster site, whose three nodes run config v1 and should run v2. The steps follow the run that delivers it.</figcaption>
</figure>

Step through the run. Before each step, say which pod a node would obey if both sent it a call
now.

<div class="course-steps" data-figure="fig-runs-executors" markdown>

1. The Cluster reconciler compares what each Machine reports with what its node should run. All
   three nodes drift, so `runs.Decide` answers `Start` with the reason `ConfigDrift`. The manager
   starts the job in a goroutine, and the reconcile returns.
   { data-lit="pod-a" data-set="pod-a=active" data-text="pa-job='job: deliver, 3 nodes'" }
2. The job takes the cluster's Lease before it reads the cluster's documents and secrets. The
   Lease names pod A as its holder. A goroutine renews it every 20 seconds, a third of
   `--run-lease-duration`.
   { data-lit="f-a-k8s pod-a" data-set="lease=active" data-text="lease-holder='holder: controller/pod-a' lease-renew='renewed every 20 seconds' pa-lease='holds the Lease'" }
3. The engine plans the delivery and takes the fencing token `site/42`, one above the record's
   token and above every node's. It saves the token in `status.run` first and then raises every
   node to it. The run gets the ID `site-20261208-42`: the cluster, the day and the token's
   generation.
   { data-lit="f-a f-a-k8s pod-a n1 n2 n3" data-set="record=written" data-text="rec-id='id: site-20261208-42' rec-fence='fence: site/42' rec-state='state: Running' rec-n1='node1: Pending' rec-n2='node2: Pending' rec-n3='node3: Pending' rec-note='resumes: none' pa-note='sends site/42' n1-fence='fence: site/42' n2-fence='fence: site/42' n3-fence='fence: site/42'" }
4. Wave 1 is node1. It gets the config on trial, and the run confirms the trial. The engine saves
   the record after each step of a node. Each save also writes the node's place in the run to
   its Machine's `status.update`, and each line of the run goes to the controller's log.
   { data-lit="f-a pod-a record" data-set="n1=blessed" data-text="n1-config='runs config v2' n1-note='confirmed' rec-n1='node1: Done'" }
5. Wave 2 is node2. It gets the config on trial until 10:24:31. Then the kernel kills pod A, which
   is out of memory. Nothing records that end. `status.run` still says `Running`, the Lease still
   names pod A, and node2's trial runs towards its deadline.
   { data-lit="record" data-set="pod-a=bad n2=trial lease=trial" data-text="pa-role='killed' pa-job='its job is gone' pa-lease=' ' n2-config='runs config v2 on trial' n2-note='trial until 10:24:31' rec-n2='node2: Trial' lease-renew='last renewed at 10:14:23'" }
6. The controller's leader election, which is another Lease, makes pod B the leader. Its
   reconcile finds an unfinished run in `status.run`. The run's executor starts with
   `controller/` and its target is still the cluster's, so `Decide` answers `Start` with the
   reason `Resume`. The job finds the cluster's Lease held and ends. `Progressing` says
   `LeaseHeld`, and pod B tries again every 30 seconds.
   { data-lit="f-b-k8s lease record" data-set="pod-b=active" data-text="pb-role='leader' pb-job='job: resume' pb-lease='waits for the Lease'" }
7. At 10:15:23, a minute after pod A's last renewal, the Lease has lapsed by pod B's clock. Pod B
   takes it over.
   { data-lit="f-b-k8s pod-b" data-set="lease=active" data-text="lease-holder='holder: controller/pod-b' lease-renew='renewed every 20 seconds' pb-lease='holds the Lease'" }
8. The engine resumes the run. It first refuses a plan whose images or config differ from the
   recorded ones. Then it takes the token `site/43` over every node. The record keeps its ID, its
   start and its trail, lists the resume in `resumes` and names pod B as its executor. The
   Cluster gets a `RunResumed` event.
   { data-lit="f-b f-b-k8s pod-b n1 n2 n3" data-set="record=written" data-text="rec-exec='executor: controller/pod-b' rec-fence='fence: site/43' rec-note='resumes: 1' pb-note='sends site/43' n1-fence='fence: site/43' n2-fence='fence: site/43' n3-fence='fence: site/43'" }
9. The resume settles what pod A sent, so that nothing is sent twice. node1 is done and stays as
   it is. node2 still runs its trial, so the run confirms it.
   { data-lit="f-b pod-b record" data-set="n2=blessed" data-text="n2-config='runs config v2' n2-note='confirmed' rec-n2='node2: Done'" }
10. Suppose pod A was frozen and not dead, and wakes now. Before every call the engine checks the
    Lease against the wall clock. Pod A finds it lapsed and sends nothing more. A call that did
    leave carries `site/42`, and node3 refuses it with the reason `STALE_FENCE`. A save of pod A's
    record fails too, because `status.run` has moved past the version that pod A read.
    { data-lit="f-a f-a-k8s lease record n3" data-set="pod-a=refused" data-text="pa-role='wakes' pa-job='sends nothing more' pa-note='site/42 is stale' n3-note='refuses site/42'" }
11. Wave 3 is node3, and the run ends `Succeeded`. The job releases the Lease and records a
    `RunSucceeded` event. The next reconcile starts no other run of this target until the
    controller has read each of the nodes again.
    { data-lit="f-b f-b-k8s pod-b" data-set="n3=blessed record=blessed lease=inactive pod-a=bad" data-text="n3-config='runs config v2' n3-note='confirmed' rec-n3='node3: Done' rec-state='state: Succeeded' lease-holder='holder: nobody' lease-renew='free' pb-job='no job' pb-lease=' ' pb-note=' ' pa-role='killed' pa-job=' ' pa-note=' '" }

</div>

At no step do two pods change one node. From step 5 to step 7 no pod changes any node, and node2
stays safe by itself: a trial that nobody confirms rolls back at its deadline.

In a cluster, the executor is `controller/` and the pod's name, such as
`controller/chalkos-controller-6d9f7-x2kq8`. The Lease's holder adds the process ID and a random
suffix to it, so that two processes of one name cannot both hold the Lease.

### A reconcile decides and a job runs

The Cluster reconciler builds a `runs.State` at every reconcile: the members with what each runs
and should run, the last record, the active job and the time. `Decide` goes through it in a fixed
order. An Operation that waits for the Lease goes first, and a pause comes next. An active job
goes on unless one of the two, or a new target, stops it. An unfinished run is settled before
anything new starts. Only then does drift count, and the first of these starts: an upgrade, a
config delivery, a bring-up, a maintenance job.

The branch for an unfinished run is the one that a restart depends on. `l` is the last record:

```go title="pkg/runs/decide.go"
--8<-- "pkg/runs/decide.go:unfinished"
```

A run of another executor blocks the cluster. The controller's own run of the same target is
resumed, after `--run-retry` when it ended `Failed`, `Paused` or `Fenced`. A record that still
says `Running` waits for no retry: its pod is dead, or its pod still holds the Lease and the job
ends there. A run whose nodes already run what they should counts as done. A run of another
target is not resumed. The controller plans a new one, once the trials that the old run left open
have ended.

`Decide` answers `Stop` for a paused cluster, for a queued Operation and for a changed target.
The manager passes that to the job's `engine.Stopper`, and the run stops at its next safe point,
between two waves, and ends `Stopped`. A pod that shuts down or loses its leadership cancels its
jobs. It waits until each run has saved where it stopped and each Lease is released.

### One test stops a run and resumes it

`pkg/runs` reads and writes no Kubernetes object, so its tests run a job against simulated nodes and
a store in memory. One test stops a delivery after its first node and resumes it from the record,
which is what a restart does:

```go title="pkg/runs/execute_test.go"
--8<-- "pkg/runs/execute_test.go:stop-and-resume"
```

`versions` returns the config of n1 and n2. The last check holds the three facts of a resume: the
run keeps its ID, the record lists one resume, and the token is the next one.

### What a run leaves behind

A run is recorded in four places. `status.run` holds a summary for kubectl and the engine's whole
record. Each Machine of the run has its `status.update`, and the phase `Updating` while the run
changes its node. The Cluster gets an Event when a run starts, resumes and ends. The controller's
log holds every line of the trail, of which the record keeps only the last one and the count. The
controller removes the values of the nodes' Secret documents from all four.

Two things live in a pod's memory alone: when it last read each node, and when a run last failed
to start. A restart forgets both. A new pod counts every node as unread until it has read it, and
it tries a failed start again at once.

### chalkctl and older controllers

chalkctl takes no Lease. It meets the controller on the nodes, token against token: the executor
with the newer token changes a node, and the other's run ends `Fenced` at its next call.
[Sharing a cluster with chalkctl](sharing-a-cluster-with-chalkctl.md) shows how a pause keeps the
two apart.

`status.run` can also hold a run that the controller cannot continue. It neither resumes nor
replaces an unfinished run of another executor (`ForeignRun`). `pkg/runrecord` reads a record in
the engine's older schema, which lacks the orchestration policy that the run began under, so the
engine cannot resume it (`NotResumable`). The controller then starts nothing on the cluster. The
annotation `fleet.chalkos.dev/abandon-run` on the Cluster, with the run's ID as its value, tells
it to take the run as over.

## Read

Read these sections in this order. They take about 30 minutes. Each one comes with something to
look for.

1. [When does a run start?](../runs.md#when-does-a-run-start), 4 minutes. Look for the run that
   a node gets when its image and its config both drift.
2. [Why does a drifting cluster start no run?](../runs.md#why-does-a-drifting-cluster-start-no-run),
   6 minutes. Look for the waits that end by themselves and the ones that end with a change of
   the Cluster.
3. [How a run stops](../runs.md#how-a-run-stops), 2 minutes. Look for why a run that stopped for
   a new target is not resumed.
4. [Where is a run recorded?](../runs.md#where-is-a-run-recorded), 6 minutes. Look for the field
   that keeps two writers from overwriting each other's record.
5. [Lease](../lease.md), the whole page, 5 minutes. Look for what the clocks of two executors
   must agree on, and what protects the nodes when they do not.
6. [What are fencing tokens?](https://chalkos.dev/operate/runs/#what-are-fencing-tokens), on the
   site of chalkos, 4 minutes. Look for which nodes a run raises to its token and which a single
   command raises.
7. [Runs of another executor](../runs.md#runs-of-another-executor) and
   [Runs of an older controller](../runs.md#runs-of-an-older-controller), 3 minutes. Look for
   what to release on a node before a run is marked abandoned.

## In the code

| Mechanism | Code |
| --- | --- |
| What to run and when, as a pure function of a cluster's state | `pkg/runs/decide.go` |
| One job for each cluster, each in a goroutine, and the request to stop | `pkg/runs/manager.go` |
| The job: bring-up, plan, start or resume, and the maintenance jobs | `pkg/runs/execute.go` |
| A node's place in the run, for its Machine's status | `pkg/runs/updates.go` |
| The state that `Decide` gets, and the `Progressing` condition | `pkg/controllers/cluster.go` |
| The Lease around a job, the job's environment, the Events and the log | `pkg/controllers/run.go` |
| When the controller last read each node | `pkg/controllers/machine.go` |
| Records in the engine's older schema | `pkg/runrecord` |
| Plans, waves, tokens, the stopper and resumes | `pkg/sdk/engine` in chalkos |
| The Lease and the store in `status.run` | `pkg/sdk/engine/kube` in chalkos |
| A node's check of the token of a call | `pkg/chalkd/fence.go` in chalkos |

The controller holds no code of the run itself. The engine, the Lease and the store are packages
of chalkos, which the controller's `go.mod` pins.

## Check yourself

Answer each question before you open it.

??? question "Pod A dies while node2 is on a trial of 10 minutes. No other pod starts for 20 minutes. What does the new pod find, and what does it do?"

    node2 runs config v1 again: nothing confirmed the trial, so the node rolled back at the
    deadline. The Lease lapsed long ago, so the new pod takes it at once. The record still says
    `Running` and its target is the cluster's, so the pod resumes the run under the next token.
    The resume records that node2 went back to its previous config, and delivers to it again.

??? question "An operator edits a MachineConfig while a run is in its second wave of three. What happens to the run?"

    The cluster's target changes, and the active job was planned from the old one. `Decide`
    answers `Stop` with the reason `SpecChanged`, and the run stops after its wave and ends
    `Stopped`. The controller does not resume it, because its plan was made for the old target.
    It plans a new run from what the nodes run now.

??? question "The controller is in the middle of a run. Alice delivers to the same cluster with chalkctl, without a pause. Which run stops, and what does the controller do next?"

    The controller's run stops. chalkctl takes no Lease, but it takes a token above every
    node's and raises the nodes to it. The controller's next call to one of them is refused with
    `STALE_FENCE`. Its run ends `Fenced`, with the newer token as the reason, and the Cluster
    gets a `RunFenced` event. After `--run-retry` the controller resumes its run under a token
    above Alice's, unless the nodes already run what they should. A pause before Alice's command
    prevents that.

??? question "Two replicas run with `--leader-elect=false`, and a cluster drifts. Both decide `Start`. How many runs change the nodes?"

    One. Both jobs try to take the cluster's Lease, and the API server lets one of them write
    it. The other job ends with the holder's name, and its replica sets `LeaseHeld` and tries
    again every half of `--run-lease-duration`. When the first run has succeeded, the second
    replica finds a run of the same target that succeeded after it last read the nodes. It
    starts nothing until it has read them again, and then finds no drift.

??? question "A run fails to start because the registry does not answer. A minute later the pod restarts. When is the run tried again? And when, had the run failed at its second node instead?"

    At once in the first case. A run that fails to start saves no record, so the time of the
    failure lives in the pod's memory, and the restart forgets it. In the second case the wait
    survives the restart: it counts `--run-retry` from when the record was last saved, which
    `status.run` holds.

## Homework

Each exercise stands alone. They need a checkout of chalkos-controller and Nix, and no cluster.
The first two run a job against simulated nodes, and the third calls `Decide` alone. The last one
uses the API server of the test environment, which the development shell provides.

### Observe: the lines of a stopped and resumed run

About 10 minutes. `TestExecuteStopsAtASafePointAndResumes` is the test shown above. Its job
prints nothing, because the test's environment has no `Say`. Write down, before you run it, the
lines that the two runs print about n1 and n2. Then add `Say` to the environment in `newLab`, in
`pkg/runs/execute_test.go`:

```go
		Front: versionFront{version: "v1"},
		Say:   t.Logf,
```

```sh
nix develop -c go test ./pkg/runs -run TestExecuteStopsAtASafePointAndResumes -v
```

??? success "The lines"

    ```text
    === RUN   TestExecuteStopsAtASafePointAndResumes
        execute.go:70: n1 runs config v1
        execute.go:70: n1: finished before the run was resumed; settled around only if changed again
        execute.go:70: n1 runs config v1 already
        execute.go:70: n2 runs config v1
    --- PASS: TestExecuteStopsAtASafePointAndResumes (0.00s)
    PASS
    ```

    The first line is the first run, which stops after n1's wave. The other three are the
    resume. It reads n1 before it acts, finds the config there and sends nothing. Only n2 gets a
    delivery. Undo the change before you go on.

### Change: another executor between the stop and the resume

About 15 minutes. Let Alice's chalkctl take a token while the run is stopped. Add `Say` as in
the exercise above, and add these lines to the same test, after `l.sim.OnEvent = nil`:

```go
		alice := "chalkctl/alice@x1"
		_, taken, err := engine.Take(t.Context(), &engine.MemoryStore{}, l.sim.View(alice), engine.TakeRequest{
			Cluster: "lab", Executor: alice, Read: []string{"n1", "n2"}, Raise: []string{"n1", "n2"}})
		t.Logf("alice took %s: %v", taken.Fence, err)
```

Alice has a store of her own, as with her own run files, so she does not see the controller's
record. Predict the token she takes, the token the resume takes, and whether the test still
passes. Then run the command of the exercise above.

??? success "The tokens"

    ```text
    === RUN   TestExecuteStopsAtASafePointAndResumes
        execute.go:70: n1 runs config v1
        execute_test.go:165: alice took lab/2: <nil>
        execute.go:70: n1 and n2 accepted fence lab/2 from chalkctl/alice@x1 at 00:00:00; this run takes lab/3
        execute.go:70: n1: finished before the run was resumed; settled around only if changed again
        execute.go:70: n1 runs config v1 already
        execute.go:70: n2 runs config v1
        execute_test.go:173: record &{APIVersion:engine.chalkos.dev/v1alpha2 ID:lab-20261223-1 Cluster:lab Kind:deliver Executor:controller/test Fence:lab/3 State:Succeeded …
    --- FAIL: TestExecuteStopsAtASafePointAndResumes (0.00s)
    ```

    Alice's store is empty, but the nodes hold `lab/1`, so she takes `lab/2`. The resume reads
    the nodes too. It finds a token above its record's, names who sent it, and takes `lab/3`. The
    run succeeds, and only the test's last check fails: it expects the token after the stopped
    run's, and the nodes had moved on. The ID carries the day of your run, and the time is that
    of the test's clock. Undo the change before you go on.

### Read: the decision after a restart

About 15 minutes. Read `decide` in `pkg/runs/decide.go` and the table of `TestDecideAfterARun`
in `pkg/runs/decide_test.go`. In each case of the table, the node n1 runs config v1 and should
run v2. Answer before you run anything: a pod dies in the middle of a run, and the operator
changes the desired config before the next pod starts. Does the new pod resume the run?

Check your answer with a case of your own. Add this line to the table, after its first case,
run the test, and correct the expectation from the failure it prints:

```go
		{name: "the pod died, then the config changed", last: run(engine.Running, "controller/c-1", now.Add(-time.Minute)), target: "sha256:older", action: runs.Start, reason: runs.ReasonResume, resume: true},
```

```sh
nix develop -c go test ./pkg/runs -run TestDecideAfterARun
```

??? success "The decision"

    ```text
    --- FAIL: TestDecideAfterARun (0.00s)
        --- FAIL: TestDecideAfterARun/the_pod_died,_then_the_config_changed (0.00s)
            decide_test.go:263: Decide = {Action:Start Job:{Kind:deliver Nodes:[n1] All:[n1] Target:sha256:603c6571841782c698d4fe5a5a887f15250951f57c5be2bc715762b96a857be7 Resume:<nil> Generation:0 Await:[]} Reason:ConfigDrift Message:delivering config: n1 runs another config than the desired one After:0s}
    FAIL
    ```

    The pod starts a run, and it is a new one: `Resume` is nil and the reason is `ConfigDrift`.
    The record's target is no longer the cluster's, so the old plan is void. The record of this
    case has no node on trial. With one, as in the case `another target, on trial`, the decision
    is `Wait` with the reason `TrialWait`, until the node has rolled the trial back.

### Read: a resume against the API server

About 10 minutes. Read `TestAnUnfinishedRunIsResumed` in `pkg/controllers/run_test.go`. It writes
a record of a pod that no longer exists into a Cluster's `status.run`. Answer before you run it:
why does the test create the Cluster paused, and why does it expect the token `c/4`?

```sh
nix develop -c go test ./pkg/controllers -run TestAnUnfinishedRunIsResumed
```

??? success "The answers"

    ```text
    ok  	github.com/chalkos-dev/chalkos-controller/pkg/controllers	4.744s
    ```

    A paused Cluster starts no run, but the controller still computes each node's desired
    config. The test needs that value first, to give its record the cluster's target. Without the
    same target the controller plans a new run, as the exercise above shows. The record holds
    the token `c/3` and the node holds no newer one, so the resume takes `c/4`. The test also
    waits for the `RunResumed` event, whose message counts the nodes that were done: `0 done`.

## Next

[The secrets store and access](the-secrets-store-and-access.md) is chapter 4. It opens the
Secret that a job's environment reads the cluster's materials from, and shows who else can read
it.

To go deeper from here:

- [How images are pinned](how-images-are-pinned.md) is the deep dive on the digests that the
  target of an upgrade is made of.
- [Operations and maintenance jobs](operations-and-maintenance-jobs.md) covers the Operations
  that go before a run, and the jobs that run when nothing drifts.
- [Runs, fencing and resuming](https://chalkos.dev/operate/runs/) is the operator's guide to
  records and tokens with chalkctl.
- [Conditions](../../reference/conditions.md#cluster-progressing) lists every reason of
  `Progressing`.
