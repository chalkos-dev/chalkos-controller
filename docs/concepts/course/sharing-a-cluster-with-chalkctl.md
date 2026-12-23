---
title: "Sharing a cluster with chalkctl"
description: "Chapter 7 of the course: how a pause, a release and a handover pass one cluster between the controller and chalkctl"
---

# Sharing a cluster with chalkctl

Chapter 7 of [the course](../index.md#the-course), and the last one. It takes about 45 minutes:
15 for this page and 30 for its readings. The homework is optional.

## The problem

The controller and chalkctl run a cluster with one engine, as
[Clusters as objects](clusters-as-objects.md) showed. Everything around the engine they keep
apart:

| What | chalkctl | The controller |
| --- | --- | --- |
| The cluster as it should be | cluster files | the Cluster, its MachinePools, Machines and MachineConfigs |
| The cluster's keys | a secrets file | the secrets store, a Secret |
| One run at a time | a run lock in its run directory | the cluster's Lease |
| The record of a run | `runs/<cluster>.json` | `status.run` of the Cluster |

Only the nodes are shared. [Runs and the Lease](runs-and-the-lease.md) showed what a node does
with two executors: it keeps the newest fencing token and refuses a call under an older one. That
keeps two runs from changing one node in turns. It does not make the two agree. The controller
delivers the config its MachineConfigs give and upgrades to the images its Cluster pins, so the
next run undoes a change that chalkctl made alone. A secrets file that one of them rotated is a
stale copy in the hands of the other.

Both tools still meet on one cluster. A cluster that chalkctl built moves under the controller. A
node whose certificate has expired needs `chalkctl node renew`, because the controller reaches a
node only with a check of its certificate's dates. The Kubernetes cluster that the controller
runs in can be down while a node needs a reboot. So a cluster needs a way to say who runs it now.

## The picture

- Three marks say who runs a cluster. One tool writes each mark, and the other obeys it.
- `spec.paused: true` on the Cluster takes the controller's hands off the cluster. The controller
  still reads every node.
- The annotation `fleet.chalkos.dev/release=true` on a paused Cluster makes the controller let
  go: it reads no node and drops its finalizers, so the objects can be deleted while the nodes
  run.
- A handover in chalkctl's run record makes chalkctl refuse every command that changes the
  cluster from those files.
- A hand-over is a sequence of these marks. After each one, its writer waits until the other
  side's status shows that the mark was seen.
- No mark is a lock. Where one is skipped, the nodes' fencing tokens decide, one node at a time.

<figure class="course-figure" id="fig-share-pause">
--8<-- "docs/concepts/course/figures/share-two-executors.svg"
<figcaption>The cluster site, which the controller runs since an import.</figcaption>
</figure>

### A pause takes the controller's hands off

Step through a pause. An operator stops the controller for a while and reboots a node with
chalkctl. Before each step, say which of the two tools may change a node now.

<div class="course-steps" data-figure="fig-share-pause" markdown>

1. A MachineConfig changed, so the controller runs the delivery `site-20261208-42`. It holds the
   Lease, and it raised every node to its token `site/42`. node1 runs the new config, and node2's
   wave is in flight.
   { data-lit="ctrl f-ctrl" data-set="lease=active node2=trial" data-text="cl-run='status.run: Running, fence site/42' lease='held by the controller' ctrl-link='run site-20261208-42 under fence site/42' n1-fence='holds fence site/42' n2-fence='holds fence site/42' n3-fence='holds fence site/42' n1-note='runs the new config' n2-note='gets the new config' n3-note='waits for its wave'" }
2. The operator sets `spec.paused: true`. `runs.Decide` answers `Stop` with the reason `Paused`.
   A stop takes effect between two waves, so node2's wave ends first. The run ends `Stopped` with
   the reason `requested`, and the controller releases the Lease.
   { data-lit="cluster" data-set="cluster=staged ctrl=inactive lease=empty node2=blessed" data-text="cl-paused='spec.paused: true' cl-run='status.run: Stopped (requested), fence site/42' lease=free ctrl-does='starts and installs nothing' ctrl-note='paused: changes nothing' ctrl-link='reads the nodes, changes none' n2-note='runs the new config' n3-note='runs the old config'" }
3. While the pause lasts, the controller still reads every node into its Machine, so the Machines
   show what anyone changes. It starts no run, no maintenance job and no Operation. It installs
   no node that waits in maintenance mode, and it reads the secrets store without writing it.
   { data-lit="ctrl f-ctrl store" data-text="m-note='show what the nodes run'" }
4. The operator wants to reboot node3 with chalkctl. chalkctl refuses at first, because its run
   record says that the controller runs the cluster. `--take-over` lifts the refusal for one
   command. `chalkctl node reboot node3 -c site --take-over` takes the token `site/43`, one above
   every fence it read, raises the three nodes to it and reboots node3.
   { data-lit="ctl f-ctl" data-set="ctl=active node3=trial" data-text="ctl-run='run: node reboot node3' ctl-note='--take-over, for one command' ctl-link='reboot under fence site/43' n1-fence='holds fence site/43' n2-fence='holds fence site/43' n3-fence='holds fence site/43' n3-note='reboots'" }
5. The operator sets `spec.paused: false`. The stopped run is the controller's own, the cluster's
   target is still the one it was planned from, and node3 still runs the old config. So the
   controller resumes the run. It takes the Lease and the token `site/44`, above the `site/43`
   that the nodes hold. The run keeps its ID and delivers node3's config.
   { data-lit="ctrl f-ctrl cluster" data-set="ctl=inactive ctrl=active cluster=blessed lease=active node3=trial" data-text="cl-paused='spec.paused: false' cl-run='status.run: Running, fence site/44' lease='held by the controller' ctrl-does='starts, installs and syncs' ctrl-note='runs the cluster' ctrl-link='resumes site-20261208-42 under fence site/44' ctl-run='no run of its own' ctl-note='refuses to run the cluster' ctl-link='no call that changes a node' n1-fence='holds fence site/44' n2-fence='holds fence site/44' n3-fence='holds fence site/44' n3-note='gets the new config' m-note='hold the remove finalizer'" }

</div>

A pause stops what would start, and lets a job in flight end by itself. A run stops at its next
safe point. The job of an Operation that holds the Lease when the pause begins goes on to its
end, and nothing of that Operation starts after it.

At the unpause, the Operations that waited go first. Then the controller decides about the
stopped run from what the nodes run by now:

- A node still drifts, and the cluster's target is the one the run was planned from. The
  controller resumes the run, as in step 5.
- Every node the controller reaches runs its desired image and config, as after the operator
  delivered them with chalkctl. The controller takes the run as done, once it has read each node
  after the run stopped and no config trial of the run is open.
- The target changed during the pause, or the annotation `fleet.chalkos.dev/abandon-run` names
  the run. The controller plans a new run from what the nodes run.

A change that chalkctl made stays only when the objects say the same, so the operator writes it
into the objects before the unpause. The secrets need the same care. chalkctl works with a copy
of the store's `secrets.json`. A command that changes that copy, such as a revocation, is
finished only when the copy is back in the store. The operator writes it with `kubectl replace`,
which the API server refuses when the store changed in the meantime.

A Provision has a `paused` field of its own, and the Cluster's pause does not set it. The
Provision of a paused Cluster still makes machines. They wait in maintenance mode until the
unpause.

### A release lets go of the nodes

A pause leaves the controller attached to the cluster: it reads the nodes, and a deleted Machine
still takes its node out of the cluster once the pause ends. To move a cluster to chalkctl for
good, the controller must let go. Step through `chalkctl cluster export`, an upgrade with chalkctl
and the way back.

<figure class="course-figure" id="fig-share-release">
--8<-- "docs/concepts/course/figures/share-two-executors.svg"
<figcaption>The same cluster, before an export hands it to chalkctl.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-share-release" markdown>

1. `chalkctl cluster export` first checks that nothing is in flight. The last run ended
   `Succeeded` or `RolledBack`, no Operation runs or waits to run, and no Machine comes from a
   Provision. Then export sets `spec.paused: true`.
   { data-lit="f-kube cluster" data-set="cluster=staged ctrl=inactive" data-text="cl-paused='spec.paused: true' ctrl-does='starts and installs nothing' ctrl-note='paused: changes nothing' ctrl-link='reads the nodes, changes none'" }
2. Export waits until the condition `Progressing` is `False` at the Cluster's new generation.
   That says that the controller saw the pause and that no job runs. Then export sets the
   annotation `fleet.chalkos.dev/release=true`. The controller answers in the condition
   `Released`, which is `False` with the reason `Releasing` while a Machine holds the remove
   finalizer.
   { data-lit="f-kube cluster machines" data-text="cl-release='release: true, Released=False (Releasing)'" }
3. The Machine reconciler drops the finalizer `fleet.chalkos.dev/remove` from each Machine and
   reads its node no more. The Cluster reconciler stops before it pins an image, builds the
   cluster or syncs the store. `Released` turns `True`.
   { data-lit="ctrl" data-set="ctrl=empty cluster=empty machines=empty" data-text="cl-release='release: true, Released=True' m-note='no finalizer left' ctrl-read='reads no node' ctrl-does='pins and syncs nothing' ctrl-note='let go of the cluster' ctrl-link='no call at all'" }
4. Export writes the directory `site-files`: `chalkos.yaml` with each image pinned to the digest
   the controller resolved, the values of the Secret documents, the secrets file at the store's
   version, and a run record. The record holds the fence of the controller's last run, `site/41`,
   and the handover back. A newer fence that a node holds goes into the record instead. Before
   the directory appears, export checks that its files give every node the config version that
   the node's Machine says the controller wants.
   { data-lit="f-kube store" data-set="ctl=written" data-text="ctl-files='cluster files: written by export' ctl-secrets='secrets file: store version 9' ctl-record='run record: back, fence site/41' ctl-note='may run the cluster'" }
5. The operator runs `chalkctl upgrade` from `site-files`. The record names no handover to the
   controller, so chalkctl takes its run lock and the token `site/42`, raises the nodes to it and
   upgrades them. Its record stays in `site-files/runs`. The controller reads no node and sees
   none of it.
   { data-lit="f-ctl" data-set="ctl=active" data-text="ctl-run='run: upgrade, Succeeded' ctl-note='runs the cluster' ctl-link='upgrade under fence site/42' n1-fence='holds fence site/42' n2-fence='holds fence site/42' n3-fence='holds fence site/42' n1-note='runs the new image' n2-note='runs the new image' n3-note='runs the new image'" }
6. The cluster goes back to the controller through a new import, and import refuses a namespace
   that holds an object of a name it would create. So the operator deletes the released objects
   with the command that export printed. No Machine holds a finalizer, so no remove phase runs
   and no node's name is retired. The nodes keep running.
   { data-lit="ctrl" data-set="cluster=absent machines=absent store=absent ctrl=inactive" data-text="ctrl-read='has no Cluster site' ctrl-does='has nothing to do here' ctrl-note='the objects are gone'" }
7. `chalkctl cluster import` creates the secrets store from the secrets file, then the
   MachineConfigs, the Cluster, paused, its MachinePools and its Machines. Under the pause the
   controller pins the images and reads every node into its Machine. It changes nothing.
   { data-lit="f-kube f-ctrl" data-set="cluster=staged store=written machines=blessed ctrl=inactive" data-text="cl-paused='spec.paused: true' cl-release='no release annotation' cl-run='status.run: none yet' store='store version 9' m-note='read from the nodes' ctrl-read='reads every node' ctrl-does='starts and installs nothing' ctrl-note='paused: changes nothing' ctrl-link='reads the nodes, changes none'" }
8. Import watches the Machines. Each one reports its node `Running` and `UpToDate`, with the
   image and the config that the objects give it. That is no drift, so import sets
   `spec.paused: false` and records the handover in `site-files/runs/site.json`. chalkctl refuses
   to run the cluster from these files again, and the controller's next run takes a token above
   `site/42`.
   { data-lit="ctl ctrl f-ctrl" data-set="cluster=blessed store=blessed ctrl=active ctl=inactive" data-text="cl-paused='spec.paused: false' ctl-files='cluster files: as of the import' ctl-secrets='secrets file: as of the import' ctl-record='run record: handed over' ctl-run='no run of its own' ctl-note='refuses to run the cluster' ctl-link='no call that changes a node' ctrl-does='starts, installs and syncs' ctrl-note='runs the cluster' ctrl-link='reads, and changes under its token' m-note='hold the remove finalizer'" }

</div>

On the controller's side, the release is two short functions. The first is the rule:

```go title="pkg/controllers/release.go"
--8<-- "pkg/controllers/release.go:released"
```

The second writes the condition that export and import wait for. Its second result tells the
Cluster's reconcile to stop there:

```go title="pkg/controllers/release.go"
--8<-- "pkg/controllers/release.go:status"
```

The annotation alone does nothing, so a stray one cannot let go of a cluster that runs. A release
stops no run either, which is why step 2 waits for `Progressing` before it sets the annotation.

Until the objects are deleted, a release can be undone: remove the annotation and unpause. The
controller reads each node again and puts the finalizer back. That fits only while the objects
still describe the nodes. After step 5 they do not, and the controller would upgrade the nodes
back to the image its Cluster pins. An import cannot make that mistake. When a node drifts from
the objects, or is not read within `--timeout`, import releases and deletes what it created:

```text
the controller would upgrade node2 to sha256:4f1c…: the files name another image than it runs.
  Upgrade it with chalkctl upgrade -c site, or name the image it runs, then import again
released and deleted what the import created; the nodes, the files and the run record are as before
```

### The nodes decide when a mark is skipped

chalkctl reads no pause, and `--take-over` does not tell the controller. The handover lives in
one run directory, so another checkout of the files does not see it. The marks tell the people
who use the two tools whose turn it is. What keeps a node from two runs is its fencing token.

If chalkctl takes over a cluster while the controller's run goes on, chalkctl's token is the
newer one. The next call of the controller's run is refused with `STALE_FENCE`, the run ends
`Fenced`, and the Cluster gets the event `RunFenced`. After `--run-retry`, 5 minutes by default,
the controller resumes the run under a token above chalkctl's. Now chalkctl's next call is
refused, and its command ends with exit status 75. No node ever takes changes from both runs in
turns. The cluster still moves back and forth between two desired states, and only a pause ends
that.

The secrets have a counter of their own, the trust generation, which a rotation or a revocation
raises on the nodes. An executor that takes a token compares the generation of its secrets with
the nodes'. With an older copy it delivers nothing:

```text
the secrets file is stale: trust generation 4 is older than 5, which node1, node2 and node3 hold. A rotation or revocation finished with a newer copy of site-secrets; use that copy. Nothing was delivered
```

The controller also shows it on each Machine, as `Ready=False` with the reason `SecretsBehind`.

### An unfinished run of another executor blocks the cluster

The controller resumes only runs whose executor starts with `controller/`. An unfinished run of
any other executor in `status.run` is neither resumed nor replaced. `Progressing` has the reason
`ForeignRun` until that executor finishes its run, or until the annotation
`fleet.chalkos.dev/abandon-run` names the run. chalkctl run from files never writes `status.run`:
it keeps its record in its run directory and takes no Lease. The rule is for an executor that
keeps its runs in the Cluster with the SDK's `RunStore`, as the controller does.

## Read

Read these sections in this order. They take about 30 minutes. Each one comes with something to
look for.

1. [What a pause stops](../pause.md#what-a-pause-stops) and
   [What happens at the unpause](../pause.md#what-happens-at-the-unpause), 5 minutes. Look for
   what a deleted Machine does while its cluster is paused.
2. [Working on a cluster with chalkctl](../pause.md#working-on-a-cluster-with-chalkctl),
   6 minutes. Look for the reason that the write-back keeps the Secret's `resourceVersion`.
3. [Release](../release.md), the whole page, 5 minutes. Look for what a deletion does that
   starts before `Released` is `True`.
4. [What changes when the chalkos controller runs a cluster?](https://chalkos.dev/operate/runs/#what-changes-when-the-chalkos-controller-runs-a-cluster),
   on the site of chalkos, 8 minutes. Look for what import does with a config file that `files`
   names, and for the record that export writes.
5. [Runs of another executor](../runs.md#runs-of-another-executor), 2 minutes. Look for whose
   runs the annotation `abandon-run` works on.
6. [How requests fit with pause, runs and the Lease](../disruptions.md#how-requests-fit-with-pause-runs-and-the-lease),
   4 minutes. Look for what a replacement's surge does under each of the three marks.

## In the code

chalkctl's side is in chalkos, which the controller's `go.mod` pins. The homework shows how to
find its files.

| Mechanism | Code |
| --- | --- |
| A pause in the decision about runs, a foreign run, an abandoned run | `pkg/runs/decide.go` |
| A pause in the decision about an Operation | `pkg/ops/decide.go` |
| No install while the cluster is paused, and what a released cluster's Machine does | `pkg/controllers/machine.go` |
| A store that is read and not written while the cluster is paused | `pkg/controllers/secrets.go` |
| A Provision's own pause | `pkg/controllers/provision.go` |
| The release rule and the `Released` condition | `pkg/controllers/release.go` |
| Where the Cluster's reconcile stops for a released cluster | `pkg/controllers/cluster.go` |
| `chalkctl cluster import` and `export` | `pkg/chalkctl/cluster_import.go` and `cluster_export.go` in chalkos |
| The handover in the run record, and `--take-over` | `pkg/chalkctl/handover.go` in chalkos |
| Objects from cluster files and back, the wait of an import, the release that both commands ask for | `pkg/fleet/kube` in chalkos |
| Taking a token above every node's, and the check of the trust generation | `pkg/sdk/engine/fence.go` in chalkos |

## Check yourself

Answer each question before you open it.

??? question "A Cluster carries `fleet.chalkos.dev/release=true` and `spec.paused: false`. What does the controller do with it?"

    It runs the cluster as before. `released` needs the pause and the annotation, so the Machines
    keep their finalizers and the nodes are read. The Cluster gets the condition `Released` with
    the status `False` and the reason `NotPaused`, and the message
    `the release annotation is set, but the cluster is not paused; pause it to release it`.

??? question "A Machine is deleted while its cluster is paused. Then the cluster is released. What happens to the node?"

    Nothing. Under the pause the Machine waits for its Operation `<machine>-remove`, which stays
    `Pending` with the reason `ClusterPaused`. The release deletes that waiting Operation and
    drops the finalizer, so the Machine goes without a remove phase. The node keeps running, and
    its name is not retired. Had the pause ended instead, the Operation would have run and taken
    the node out of the cluster.

??? question "A pause ended, and `Progressing` says that the controller takes the stopped run as done. What happened during the pause?"

    Someone brought the remaining nodes to their desired image and config, as with
    `chalkctl config apply --take-over` on files that give the same config. The controller has
    read each node after the run stopped, and no config trial of the run is open, so the run has
    nothing left to do. It stays `Stopped` in `status.run` until the next run replaces it.

??? question "During a pause, an operator revokes a client with chalkctl and a copy of the secrets. The unpause follows without the write-back. What does the controller do?"

    It changes no node. The revocation raised the trust generation on the nodes, and the store
    still holds the older one. Each Machine turns `Ready=False` with the reason `SecretsBehind`,
    and a run that tries to take its token is refused with `the secrets file is stale`. The
    controller goes on once the newer copy is in the store.

??? question "An operator runs `chalkctl upgrade --take-over` on an imported cluster without a pause, and the controller is idle. What do the nodes run an hour later?"

    The image that the Cluster pins. No token conflict stops chalkctl, since no run of the
    controller is in flight, and the upgrade succeeds. The controller then reads the nodes, finds
    that they run another image than their pool's, and upgrades them back under a newer token.
    The fencing tokens order the two runs. They do not settle which desired state is right. That
    takes a change of the objects.

## Homework

Each exercise stands alone. They need a checkout of chalkos-controller and Nix, and no cluster.
The first command of each exercise takes a few minutes the first time, while Nix fetches the
development shell.

### Observe: what the unpause decides

About 10 minutes. `runs.Decide` is a function of a cluster's state, so a test can print its
answers. Save this file as `pkg/runs/unpause_test.go`. It describes a cluster whose delivery a
pause stopped an hour ago, before node3 got its config `v2`:

```go title="pkg/runs/unpause_test.go"
package runs_test

import (
	"testing"
	"time"

	"github.com/chalkos-dev/chalkos/pkg/sdk/engine"

	"github.com/chalkos-dev/chalkos-controller/pkg/runs"
)

// TestUnpause prints what the controller decides about a cluster whose run a pause stopped an
// hour ago, before node3 got its config v2.
func TestUnpause(t *testing.T) {
	stopped := &engine.Record{
		ID: "site-20261208-42", Kind: engine.KindDeliver, Executor: "controller/c-0",
		State: engine.Stopped, Updated: now.Add(-time.Hour),
		Policies: map[string]engine.PolicySelection{"": {Source: "running"}},
	}
	for _, c := range []struct {
		name   string
		change func(*runs.State)
	}{
		{"still paused", func(s *runs.State) { s.Paused = true }},
		{"unpaused", func(s *runs.State) {}},
		{"unpaused, chalkctl delivered v2 to node3", func(s *runs.State) { s.Members[0].Config = "v2" }},
		{"unpaused, a MachineConfig edited during the pause", func(s *runs.State) { s.LastTarget = "sha256:older" }},
		{"unpaused, the run marked abandoned", func(s *runs.State) { s.Abandoned = stopped.ID }},
	} {
		node3 := current("node3")
		node3.DesiredConfig, node3.Observed = "v2", now
		s := state(node3)
		s.Last, s.LastTarget = stopped, s.Target
		c.change(&s)
		d := runs.Decide(s)
		t.Logf("%s:\n    %s, %s: %s", c.name, d.Action, d.Reason, d.Message)
	}
}
```

Write down the action and the reason you expect for each of the five cases. Then run it, and
delete the file afterwards:

```sh
nix develop -c go test ./pkg/runs -run TestUnpause -v
rm pkg/runs/unpause_test.go
```

??? success "The five decisions"

    ```text
    === RUN   TestUnpause
        unpause_test.go:36: still paused:
                Nothing, Paused: the cluster is paused, so the controller starts no run
        unpause_test.go:36: unpaused:
                Start, Resume: resuming run site-20261208-42 (Stopped)
        unpause_test.go:36: unpaused, chalkctl delivered v2 to node3:
                Nothing, UpToDate: run site-20261208-42 is unfinished (Stopped), but every node the controller reaches runs its desired image and config, so the controller takes it as done
        unpause_test.go:36: unpaused, a MachineConfig edited during the pause:
                Start, ConfigDrift: delivering config: node3 runs another config than the desired one
        unpause_test.go:36: unpaused, the run marked abandoned:
                Start, ConfigDrift: delivering config: node3 runs another config than the desired one
    --- PASS: TestUnpause (0.00s)
    PASS
    ```

    The last two cases start a new run and resume nothing. A resume continues the old run's plan
    and keeps its ID. A new run is planned from what the nodes run now. The messages are the ones
    an operator reads in the Cluster's `Progressing` condition.

### Change: a release without the pause

About 10 minutes. In `pkg/controllers/release.go`, make `released` return `releaseAsked(c)` alone.
Predict which case of `TestReleased` fails. Then predict what `TestTheReleasedCondition` finds
after it unpauses its released Cluster, and run both. The second test starts the API server of the
test environment and waits half a minute for a Machine:

```sh
nix develop -c go test ./pkg/controllers -run 'TestReleased$|TestTheReleasedCondition$'
```

??? success "The two failures"

    ```text
    --- FAIL: TestReleased (0.00s)
        release_unit_test.go:25: annotated, not paused: asked true, released true
    ...
    --- FAIL: TestTheReleasedCondition (34.20s)
        release_test.go:139: context deadline exceeded: Machine n1: finalizers []
    FAIL
    ```

    The first failure is the rule itself. The second shows what the rule protects. The test
    unpauses a Cluster that still carries the annotation and expects the controller to run it as
    before, with the finalizer back on the Machine `n1`. With the change, the Machine's reconcile
    still counts the cluster as released: it never reads the node and never sets the finalizer,
    so deleting the Machine of a running cluster would leave its node in the cluster. Undo the
    change before you go on.

### Read: chalkctl's side of the hand-over

About 15 minutes. The controller builds against the chalkos module that its `go.mod` pins, so
chalkctl's code is on the disk already. Print its directory:

```sh
nix develop -c go list -m -f '{{.Dir}}' github.com/chalkos-dev/chalkos
```

In that directory, read `pkg/chalkctl/handover.go` and `Release` in `pkg/fleet/kube/release.go`.
Answer three questions:

1. Which field makes chalkctl refuse a command, and where is it stored?
2. What does `--take-over` change in that field?
3. `Release` reads `Progressing` together with its `observedGeneration`. What could go wrong
   without the second check?

??? success "The answers"

    1. `Handover.To` of the cluster's run record, the file `runs/<cluster>.json` of one run
       directory. `handedOver` reads it, and `checkHandover` turns it into the refusal. Another
       checkout with its own run directory has no such record.
    2. Nothing. `checkHandover` prints a note on standard error and lets the command go on. The
       handover stays in the record, so the next command without the flag is refused again.
    3. A `Progressing` that is `False` could date from before the pause, written for the
       generation in which the controller was still free to start a run. A run could then start
       between that reading and the annotation, and a release stops no run. A condition at the
       Cluster's current generation says that the controller decided with the pause in view.

An export and an import on real nodes are outside this homework. They need a cluster that
chalkctl built from files, since export refuses a cluster with Machines that a Provision made.

## Next

This chapter ends the course. Three deep dives go one level further:

- [Changing the API](changing-the-api.md) follows a new field from its Go type to the CRD, the
  cluster files and the reference.
- [How images are pinned](how-images-are-pinned.md) explains the digests that step 4 of the
  export wrote into `chalkos.yaml`.
- [The class contract](the-class-contract.md) lists what a ProvisionClass must keep to for the
  controller to make and replace its machines.

The operator's side of this chapter is in [Pause](../pause.md) and [Release](../release.md), and
in [Runs and the run lock](https://chalkos.dev/operate/runs/) on the site of chalkos.
