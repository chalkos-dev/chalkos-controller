---
title: "Pause"
description: "What pausing a Cluster stops in the chalkos controller, what it lets finish, and how to hand a paused cluster to chalkctl and back"
---

# Pause

`paused: true` on a Cluster stops the controller from changing the cluster: it starts no run, no
maintenance job and no Operation on it, installs no node, and does not sync its secrets store. A
pause is how a cluster waits for another, and how an operator takes the cluster over with chalkctl
for a while.

```sh
kubectl patch cluster site -n chalkos --type merge -p '{"spec":{"paused":true}}'
kubectl patch cluster site -n chalkos --type merge -p '{"spec":{"paused":false}}'
```

[Sharing a cluster with chalkctl](course/sharing-a-cluster-with-chalkctl.md), a chapter of the
course, steps through a pause in which an operator reboots a node with chalkctl.

## What a pause stops

A pause asks the cluster's run to stop at its next [safe point](runs.md#how-a-run-stops). The run
ends `Stopped` with reason `requested`:

```text
$ kubectl patch cluster site -n chalkos --type merge -p '{"spec":{"paused":true}}'
cluster.fleet.chalkos.dev/site patched
$ kubectl get cluster site -n chalkos -w
NAME   FLAVOR   READY   PAUSED   RUN       AGE
site   k8s      True    true     Running   3d
site   k8s      True    true     Stopped   3d
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.run.reason}'
requested
```

While the pause lasts:

- No run and no [maintenance job](maintenance-jobs.md) starts. The Cluster's `Progressing`
  condition has reason `Paused`.
- No [Operation](operations.md) of the cluster starts. An Operation stays `Pending`, or `Paused` at
  a rotation's guards or while it waits to retry, with reason `ClusterPaused`. A refresh of
  [stale outputs](stale-outputs.md) waits too.
- No node is installed. A Machine in maintenance mode stays `Maintenance` with `Installed=False`,
  reason `Paused`.
- The [secrets store](clusters.md#the-secrets-store) is not synced, and a cluster without a store
  gets none. `SecretsReady` has reason `Paused`. No rotation or revocation the controller starts
  writes the store.
- Deleting a Machine waits: its `<machine>-remove` Operation starts once the Cluster is unpaused.

The controller still reads every node into its Machine, so the Machines show what chalkctl or
anyone else changes.

### What a pause lets finish

A pause does not stop the job of an Operation that holds the cluster's [Lease](lease.md) when the
pause begins: that attempt goes on until it ends. Nothing of the Operation starts after it while
the pause lasts. A rotation whose finish reaches its guards after the pause began stays `Paused`
until the unpause, and an attempt that failed waits for the unpause before it is tried again:

```text
$ kubectl get cop site-ca-2026 -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
the cluster site is paused, so the controller starts nothing of the Operation; unpause it to go on
```

## What happens at the unpause

Once the pause ends, the Operations that waited go first, oldest first, and then the cluster's
runs. The controller resumes the stopped run when the cluster's target is still the one the run was
planned from. If every node it reaches already runs its desired image and config, as after the
operator changed them with chalkctl, the controller takes the stopped run as done and resumes
nothing. A run whose target changed while the cluster was paused is not resumed; the controller
plans a new one.

## Working on a cluster with chalkctl

chalkctl run from cluster document files and a secrets file takes its own run lock in its run
directory, not the cluster's Lease, and keeps its run record there, not in `status.run`. The two
executors meet only on the nodes, through the fencing tokens: whichever took the newer token
wins, and the other one's next change is refused. If chalkctl takes over a cluster whose
controller run goes on, that run ends `Fenced`, and after `--run-retry` the controller resumes it
under a newer token, which fences chalkctl out in turn. Pause the cluster first.

To work on a cluster with chalkctl:

1. Pause the Cluster and wait until its run is no longer `Running`:

   ```sh
   kubectl patch cluster site -n chalkos --type merge -p '{"spec":{"paused":true}}'
   kubectl wait cluster site -n chalkos --for=jsonpath='{.status.run.state}'=Stopped --timeout=30m
   ```

   A cluster whose last run had ended, or that has no run record, has nothing to wait for.

2. Take the secrets file out of the store, and run chalkctl with it and with cluster documents
   that describe the same cluster:

   ```sh
   kubectl get secret site-secrets -n chalkos -o json > site-secrets.json
   jq -r '.data["secrets.json"] | @base64d' site-secrets.json > secrets.json
   ```

   `site-secrets.json` keeps the Secret's `resourceVersion`, which the write-back below checks.

   In the run directory of a cluster that `chalkctl cluster import` handed to the controller,
   chalkctl refuses every command that runs the cluster. Pass `--take-over` to such a command. It
   lifts the refusal for that one command, as
   [What changes when the chalkos controller runs a cluster?](https://chalkos.dev/operate/runs/#what-changes-when-the-chalkos-controller-runs-a-cluster)
   describes.

   Both files hold the cluster CA's key. Delete them with `shred -u secrets.json site-secrets.json`
   once the store has them back.

To hand the cluster back:

1. Write what chalkctl changed into the objects. The controller delivers the config its
   MachineConfigs give and upgrades to the images its Cluster pins, so a change made with chalkctl
   alone is undone by the next run.
2. If chalkctl changed the secrets file, as a bring-up, a revocation or a certificate renewal
   does, write it back into the store:

   ```sh
   jq --arg s "$(base64 -w0 secrets.json)" '.data["secrets.json"] = $s' site-secrets.json \
     | kubectl replace -f -
   ```

   The controller may have written the store in the meantime, as when it synced the materials
   of a new image. `kubectl replace` sends the exported `resourceVersion`, so the API
   server refuses the write with a conflict if the store changed. Then export the store again,
   bring chalkctl's changes into the new copy, and replace it from there.

   A store left behind shows as `Ready=False` with reason `SecretsBehind` on the Machines whose
   nodes hold a newer trust generation.
3. Decide about the controller's stopped run. When the desired state did not change and every
   node the controller reaches runs its desired image and config, the controller takes the
   stopped run as done once the pause ends, and resumes nothing. It does so only after it read
   each node after the run stopped, and once no config trial of the run is open, since a resume
   confirms such a trial. The Cluster's `Progressing` condition says so:

   ```text
   run site-20261208-42 is unfinished (Stopped), but every node the controller reaches runs its desired image and config, so the controller takes it as done
   ```

   When some node still runs another image or config, the controller resumes the run as soon as
   the pause ends. To have it plan afresh from what the nodes run now instead, mark the run
   abandoned, as [Runs of another executor](runs.md#runs-of-another-executor) describes:

   ```sh
   kubectl annotate cluster site -n chalkos fleet.chalkos.dev/abandon-run=site-20261208-42
   ```

4. Unpause:

   ```sh
   kubectl patch cluster site -n chalkos --type merge -p '{"spec":{"paused":false}}'
   ```

A node whose certificate has expired needs `chalkctl node renew` this way, since the controller
reaches a node only with a check of its certificate's dates.

## Pausing a Provision

A Provision has a `paused` field of its own. `paused: true` stops the controller from changing the
Provision's members and objects; [Provisioning](provisioning.md) describes Provisions. Pausing the
Cluster does not pause its Provisions.
