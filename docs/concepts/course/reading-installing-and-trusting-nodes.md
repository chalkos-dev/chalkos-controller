---
title: "Reading, installing and trusting nodes"
description: "Chapter 2 of the course: how the controller reads a node into its Machine, installs one from maintenance mode and hands it the cluster's trust"
---

# Reading, installing and trusting nodes

Chapter 2 of [the course](../index.md#the-course). It takes about 45 minutes: 15 for this page
and 30 for its readings. The homework is optional.

## The problem

A Machine is a name and an address. Nothing at that address knows of Kubernetes: chalkd serves
the node API of chalkos, reports to nobody and watches no object. The controller has to ask, and
four things can answer: the cluster's node of that name, another node, a machine that waits in
maintenance mode, or nothing.

The third is the hard one. A machine in maintenance mode has no node certificate, so nothing
proves who it is. An install hands it the node's config, a certificate for the node's name and
the cluster's trust. A server that only claims to wait would get all three.

[Boot, disks and the chain of trust](https://chalkos.dev/how-it-works/course/boot-disks-and-the-chain-of-trust/)
and [The node API](https://chalkos.dev/how-it-works/course/the-node-api/), two chapters of the
chalkos course, show how chalkctl handles this with a secrets file and an operator at the
console. The controller does it from a Secret, with nobody at the console.

## The picture

- Three reconcilers write one Machine. The MachinePool reconciler creates it. The Cluster
  reconciler writes what the node should run. The Machine reconciler writes what the node runs,
  and the condition `UpToDate` compares the two.
- The Machine reconciler reaches a node as chalkctl does. It reads the cluster's secrets store and
  issues itself an admin certificate for one reconcile.
- It verifies an installed node by the cluster CA, for the Machine's name.
- It pins a node in maintenance mode to the certificate the node presents, and records the
  fingerprint in the Machine before it sends anything.
- An install carries the node's identity and the cluster's trust.
- Nodes do not push. Every read is the controller's own, on a timer.

<figure class="course-figure" id="fig-reconcile-node">
--8<-- "docs/concepts/course/figures/reconcile-node.svg"
<figcaption>The cluster site runs three nodes. The steps below add node4, a machine that booted
the installer.</figcaption>
</figure>

Step through the first minutes of `node4`. At each step, say what the machine at the address has
received so far.

<div class="course-steps" data-figure="fig-reconcile-node" markdown>

1. An operator adds `node4` at `192.168.1.14` to the `machines` of the pool `servers`. The
   MachinePool reconciler creates the Machine `node4` from the entry. The pool owns it, and its
   label `fleet.chalkos.dev/cluster` names `site`.
   { data-lit="pool f-pool r-pool" data-set="machine=written" data-text="pool-note='machines: node1 to node4'" }
2. The pool's change and the new Machine both queue the Cluster. Its reconciler builds the
   cluster from the objects, as chalkctl builds it from files. `node4` is a member now. The
   reconciler computes the version of the config `node4` gets, reads the root hash of the pool's
   image, and writes both to the Machine's status.
   { data-lit="cluster f-cluster r-cluster machine" data-text="cluster-members='members: node1 to node4' machine-desired-image='desired image: 3b0c51e2…' machine-desired-config='desired config: d2935c0e…' machine-uptodate='UpToDate: Unknown, NotObserved'" }
3. The new Machine queues the Machine reconciler too. It reads the Cluster, and then the secrets
   store past the cache. From the store's cluster CA it issues an admin certificate named
   `chalkos-controller`. The certificate lives for an hour and stays in memory.
   { data-lit="store f-store r-machine f-machine" data-text="r-admin='admin certificate: 1 hour, in memory'" }
4. The reconciler dials `192.168.1.14` and expects `node4`, with a certificate that the cluster's
   CAs issued. chalkd presents a self-signed certificate, so the check fails. The SDK then asks
   for the node's mode over a connection it does not verify. The answer is maintenance mode, and
   whoever sits at the address could have given it.
   { data-lit="r-machine f-read node" data-text="r-conn='connection: not verified' r-result='last read: says maintenance mode'" }
5. The Cluster is not paused, so the reconciler prepares an install. The Machine has no
   `spec.fingerprint`, so the node is trusted on first use: the reconciler dials again, pinned
   to the certificate it saw. Before it sends anything, it writes the fingerprint to
   `status.os.fingerprint`, sets the phase `Installing` and records the event
   `FingerprintPinned`. An operator can compare the fingerprint with the console.
   { data-lit="r-machine f-read node console f-machine" data-set="machine=trial" data-text="r-conn='connection: pinned to 9f86d081…' machine-phase='phase: Installing' machine-installed='Installed: False, Installing' machine-ready='Ready: False, Installing' machine-fp='os.fingerprint: 9f86d081…'" }
6. The checks follow, and the node still gets nothing. The reconciler builds the config of
   `node4`, reads the pool's image from its registry by the digest that the Cluster's status
   pins, and checks the documents against that image. It reads the store again and stops when
   the store moved on.
   Then it puts the finalizer `fleet.chalkos.dev/remove` on the Machine: from the next step on,
   a certificate for the name `node4` may exist.
   { data-lit="r-machine registry store f-store machine f-machine" data-text="machine-final='finalizers: fleet.chalkos.dev/remove'" }
7. The install goes over the pinned connection. It carries the checked config, a node
   certificate and key that the cluster's node issuer issued for `node4`, the trust bundle and
   the image's reference by digest. The node pulls the image and writes it to the system disk
   that its config names. It accepts the install and reboots. The reconciler records
   `InstallSent` and comes back after 30 seconds.
   { data-lit="r-machine f-install node holds registry machine" data-set="holds=written" data-text="node-mode='installs, then reboots' node-image='image: 3b0c51e2…, on its disk' node-identity='node certificate: for node4' node-trust='trust bundle: generation 7' node-config='config: d2935c0e…' machine-installed='Installed: False, Rebooting' machine-ready='Ready: False, Rebooting' r-next='next read: in 30 seconds'" }
8. While the node reboots, nothing answers. The phase turns `Unreachable`, and `Installed` keeps
   the reason `Rebooting`. The reconciler tries again after 30 seconds, then after waits that
   grow up to 2 minutes.
   { data-lit="r-machine f-read node machine" data-text="node-mode='boots the installed image' node-cert='serves nothing yet' node-accepts=' ' r-conn='connection: none' r-result='last read: no answer' r-next='next read: 30 s, later up to 2 min' machine-phase='phase: Unreachable' machine-ready='Ready: False, Unreachable'" }
9. chalkd answers in normal mode with its node certificate. The reconciler verifies it with the
   cluster's CAs, for the name `node4`, and reads the node's status. It writes the image and the
   config the node runs, the certificate's expiry and the trust generation the node holds, which
   is the store's. The phase turns `Running`, and the event `Installed` names the image. The
   node runs what the Cluster reconciler asked for, so `UpToDate` turns `True`.
   { data-lit="r-machine f-read node holds machine f-machine" data-set="node=trusted holds=active machine=blessed" data-text="node-mode='normal mode' node-cert='serves its node certificate' node-accepts='accepts clients of the cluster CA' r-conn='connection: verified, for node4' r-result='last read: node4, installed' r-next='next read: in 2 minutes' machine-phase='phase: Running' machine-installed='Installed: True' machine-ready='Ready: True, Reachable' machine-uptodate='UpToDate: True' machine-running-image='runs image: 3b0c51e2…' machine-running-config='runs config: d2935c0e…'" }
10. That write changes what the Cluster reconciler watches on a Machine, so it runs once more.
    The Machine reconciler noted that its read found no managed materials on the node: the node
    is installed, and has not joined. Where the cluster's images declare a bootstrap, the Cluster
    reconciler now starts a run that joins the node.
    { data-lit="r-cluster f-cluster cluster r-machine machine" data-text="r-result='last read: no materials yet'" }

</div>

The machine received nothing before step 7. The Machine never showed the phase `Maintenance`:
that phase is for a node that waits and is not installed, as in a paused Cluster.

### A read ends in one of five ways

Every read starts as step 4 does. What the reconciler does next depends on who answers:

| At the address | The Machine | Read again after |
| --- | --- | --- |
| The node of that name, with a certificate of the cluster | `Running`, with `Ready=True` | `--observe-interval`, 2 minutes |
| A node of the cluster under another name | `Unreachable`, with the reason `OtherNode` | `--observe-interval` |
| A server with another certificate, and the Machine never ran installed | The install | `--retry-interval`, 30 seconds, once it is sent |
| A server with another certificate, and the Machine ran installed | `Unreachable`, with the reason `UnknownIdentity` | `--observe-interval` |
| Nothing, or any other error | `Unreachable`, with the reason `Unreachable` | `--retry-interval`, then longer |

An `Unreachable` Machine keeps the rest of its status from the last read, and `UpToDate` turns
`Unknown`. The server of the third and fourth rows may say that it waits in maintenance mode. A
node whose image carries a Bootstrap CA refuses the admin certificate, so it cannot say so. A node
of another cluster has another certificate too. The last three rows in code:

```go title="pkg/controllers/machine.go"
--8<-- "pkg/controllers/machine.go:not-installed"
```

`ranInstalled` holds once a read has recorded an image or a certificate's expiry in the Machine.
From then on a server that presents an unknown certificate gets no install, whatever it says about
its mode, until an operator sets `spec.fingerprint` from its console.

### An install sends nothing before it pins

`node.Install` keeps one order. It checks that the name may still be issued, dials and pins,
calls back to record the fingerprint, runs every check that needs no node, reads the store again,
calls back for the finalizer, and only then sends. A step that fails ends the attempt with a
reason in `Installed=False`. A reason that passes, such as `ImageUnreadable`, is tried again soon.
A reason that stands, such as `ConfigRefused`, turns the phase `Failed`. The controller tries it
again every `--observe-interval`, so it picks up a corrected MachineConfig by itself.

A test of this flow reads what its fake node received:

```go title="pkg/controllers/install_test.go"
--8<-- "pkg/controllers/install_test.go:header"
```

The fake node runs an image, so it installs in place. The image comes by digest, and the node
certificate chains to the cluster CA and names the Machine. The trust bundle beside it holds the
cluster's CAs, its node issuer, the trust generation and the signed revocation lists. The install
carries no managed materials. A node gets those when it joins, which is a run's work and the subject
of [Runs and the Lease](runs-and-the-lease.md).

Each later read compares the generation the node holds with the store's. A node with a newer one
shows that the store is an older copy, and its Machine turns `Ready=False` with `SecretsBehind`.
The Cluster's `status.trust` shows what the store records, with nothing secret in it.
[The secrets store and access](the-secrets-store-and-access.md) covers the store and the
bootstrap clients.

### Timers stand in for the events nodes never send

A reconciler runs when an object it watches changes, and a write to a status wakes almost nobody:

| Reconciler | Runs after a change of | Comes back by itself |
| --- | --- | --- |
| MachinePool | its spec, or a Machine it owns or lists | never |
| Cluster | its spec or annotations, an object that names it, any MachineConfig of the namespace, what a read found on a Machine, the end of its job | every `--observe-interval`, sooner after a failed read of the store or an image |
| Machine | its spec, labels or annotations, its pool's spec, its Cluster's spec or annotations, the end of the cluster's run, an Operation on it | 2 minutes after a read, 30 seconds after a failure, then longer |

Secrets and registries are not watched. The controller reads the store past its cache, so it
needs no permission to list Secrets, and a timer brings it back to a registry that did not
answer. One function spaces the reads of a node that stays away:

```go title="pkg/controllers/machine.go"
--8<-- "pkg/controllers/machine.go:backoff"
```

## Read

Read these sections in this order. They take about 30 minutes. Each one comes with something to
look for.

1. [What the controller reads from installed nodes](../machines.md#what-the-controller-reads-from-installed-nodes),
   with its table of phases, 5 minutes. Look for the two fields of the status that a read keeps
   when the node stops answering.
2. [Members and desired config versions](../clusters.md#members-and-desired-config-versions),
   3 minutes. Look for what stands in a version where the config holds a Secret value.
3. [A node in maintenance mode is trusted by its fingerprint](https://chalkos.dev/how-it-works/node/security/#a-node-in-maintenance-mode-is-trusted-by-its-fingerprint),
   on the site of chalkos, 4 minutes. Look for what the node's certificate is good for after a
   reboot.
4. [Trusting the node](../machines.md#trusting-the-node), 5 minutes. Look for what happens on
   an attempt that meets another fingerprint, with `spec.fingerprint` and without it.
5. [Installing a node from maintenance mode](../machines.md#installing-a-node-from-maintenance-mode)
   and [When an install does not happen](../machines.md#when-an-install-does-not-happen),
   6 minutes. Look for the two ways a node installs, and for which one pulls nothing.
6. [A server at an installed node's address](../machines.md#a-server-at-an-installed-nodes-address),
   3 minutes. Look for what such a server could gain from an install.
7. [The trust status](../clusters.md#the-trust-status), 2 minutes, and
   [The trust generation refuses a stale secrets file](https://chalkos.dev/how-it-works/node/trust/#the-trust-generation-refuses-a-stale-secrets-file),
   2 minutes. Look for the field of a Machine that the Cluster's `generation` is compared with.

The reference lists every reason of [`Installed`](../../reference/conditions.md#installed) and
every [event of a Machine](../../reference/events.md#machine).

## In the code

| Mechanism | Code |
| --- | --- |
| A Machine for each entry of a pool's `machines` | `pkg/controllers/machinepool.go` |
| The members, each node's desired config version and its pool's root hash, the trust status | `pkg/controllers/cluster.go` |
| The comparison behind `UpToDate` | `pkg/controllers/uptodate.go` |
| A Machine's reconcile: the read, its outcomes, the install's callbacks, the waits | `pkg/controllers/machine.go` |
| Reading a node, and recognising a certificate that the cluster's CAs did not issue | `pkg/node/observe.go` |
| The install: its order, its reasons, and the scrubbing of Secret values | `pkg/node/install.go` |
| The predicates and maps of the watches | `pkg/controllers/watch.go` |
| Watches added at run time, for the kinds a ProvisionClass reads | `pkg/controllers/refwatch.go` |
| chalkd nodes inside a test process | `pkg/node/nodetest` |
| The dials, the admin certificate and the install's header | `pkg/sdk` of chalkos |
| The store's Secret and its trust status | `pkg/sdk/secretsource/kube` of chalkos |

`pkg/node` uses no Kubernetes object, so its tests need no API server.

## Check yourself

Answer each question before you open it.

??? question "The controller records a fingerprint for a new machine. Before the install is sent, the machine loses power and boots again. What does the next attempt do?"

    The machine made a new certificate when it booted. Without `spec.fingerprint`, the controller
    records the new fingerprint, warns with the event `FingerprintChanged`, which names both, and
    installs all the same: each attempt trusts on first use. With `spec.fingerprint` set to the
    first one, the TLS handshake fails and the node gets no call. The Machine turns `Failed` with
    the reason `FingerprintMismatch`, and its message names the fingerprint the node presents now.

??? question "An operator deletes a Machine while its node reboots into the install. Does the Machine go at once?"

    No. The finalizer `fleet.chalkos.dev/remove` was put on the Machine before the install was
    sent, because from then on the node may hold a certificate for its name. The controller
    creates the Operation `<machine>-remove`, which retires the name, and removes the finalizer
    once it has succeeded. A Machine whose install stopped before it was sent has no finalizer
    and goes at once.

??? question "Someone edits a MachineConfig that the pool of node4 names. What changes on the Machine node4 before any node is touched?"

    A change of any MachineConfig queues every Cluster of the namespace. The Cluster reconciler
    computes a new version and writes it to `status.config.desired`. The same write compares it
    with `status.config.running`, so `UpToDate` turns `False` with the reason `ConfigDrift`. The
    Machine reconciler does not run: a status is none of its triggers. A run delivers the config,
    which is the next chapter's subject.

??? question "A backup from last week replaces the Secret of the secrets store. A revocation happened since. What do the Machines show?"

    The nodes hold a newer trust generation than the store now records. Each read still succeeds,
    because the cluster CA is the same, and turns the Machine `Ready=False` with the reason
    `SecretsBehind`. The message says to restore the newer copy. `UpToDate` is still compared,
    since the read itself reached the node.

??? question "node2 is switched off for a day. How much of the controller's work does it take?"

    One read every 2 minutes, of 10 seconds at most, on one of four workers. The first retries
    come after 30 seconds, and the wait then grows with the time the node has been away, up to
    `--observe-interval`. The Machine shows `Unreachable` and keeps the image and the config of
    the last read.

## Homework

Each exercise stands alone. They need a checkout of chalkos-controller and Nix, and no cluster.
The tests run chalkd nodes inside the test process, from `pkg/node/nodetest`.

### Observe: three servers that are no installed node

About 10 minutes. Three tests of `pkg/node` read a node with `Observe`: a node in maintenance
mode, an installed node of another cluster, and a node in maintenance mode whose image carries a
Bootstrap CA. Each chalkd logs the TLS handshakes that fail on its side. Write down, for each
test, how many handshakes fail and which side refuses. Then run them:

```sh
nix develop -c go test ./pkg/node -v \
  -run 'TestObserveAMaintenanceNode|TestObserveANodeOfAnotherCluster|TestObserveABootstrapNode'
```

??? success "The log"

    ```text
    === RUN   TestObserveAMaintenanceNode
    2026/12/23 16:34:05 http: TLS handshake error from 127.0.0.1:57260: remote error: tls: bad certificate
    --- PASS: TestObserveAMaintenanceNode (0.01s)
    === RUN   TestObserveANodeOfAnotherCluster
    2026/12/23 16:34:05 http: TLS handshake error from 127.0.0.1:39322: remote error: tls: bad certificate
    2026/12/23 16:34:05 http: TLS handshake error from 127.0.0.1:39324: tls: failed to verify certificate: x509: certificate signed by unknown authority (possibly because of "x509: ECDSA verification failure" while trying to verify candidate authority certificate "chalkos cluster CA c 2026-12")
    --- PASS: TestObserveANodeOfAnotherCluster (0.01s)
    === RUN   TestObserveABootstrapNode
    2026/12/23 16:34:05 http: TLS handshake error from 127.0.0.1:48564: remote error: tls: bad certificate
    2026/12/23 16:34:05 http: TLS handshake error from 127.0.0.1:48568: tls: client didn't provide a certificate
    --- PASS: TestObserveABootstrapNode (0.01s)
    PASS
    ```

    The first line of each test is the verified dial. The client refuses the node's certificate,
    which the cluster's CAs did not issue, and the node logs the client's alert. The node in
    maintenance mode then answers the question about its mode, so no second line follows and
    `Observe` returns `ErrNotInstalled`. The node of another cluster refuses the admin
    certificate, which its own cluster CA did not issue. The node with a Bootstrap CA asks for a
    client of that CA, and the client has none to present. Neither says which mode it runs in,
    so `UnknownCertificate` reports both.

### Read: the waits after a failed read

About 10 minutes. Read `backoff` in `pkg/controllers/machine.go` and `TestBackoff` in
`pkg/controllers/backoff_test.go`. The flags have their defaults. Answer before you run anything:
how long does the reconciler wait when the condition has stood for 45 seconds, and for 5 minutes?
Then add these lines to the end of `TestBackoff` and run it:

```go
t.Errorf("after 45s: %s, after 5m: %s",
	r.backoff(unreachableFor(45*time.Second), v1.ConditionReady, ReasonUnreachable).Round(time.Second),
	r.backoff(unreachableFor(5*time.Minute), v1.ConditionReady, ReasonUnreachable))
```

```sh
nix develop -c go test ./pkg/controllers -run 'TestBackoff$'
```

??? success "The waits"

    ```text
    --- FAIL: TestBackoff (0.00s)
        backoff_test.go:35: after 45s: 45s, after 5m: 2m0s
    FAIL
    ```

    The wait is the time since the condition's last transition, held between `--retry-interval`
    and `--observe-interval`. A node that stops answering is read after 30 seconds, after 30 more,
    then after 60, then every 120. The time counts from the moment `Ready` turned `False`. When
    only the reason changes, the next wait is `--retry-interval` once, and the one after counts
    from that same moment. Remove the lines again.

### Change: drop the guard of an installed node's address

About 15 minutes. In `pkg/controllers/machine.go`, make `ranInstalled` return `false`. Predict
what `TestAnUnknownCertificateAtAnInstalledMachine` in `pkg/controllers/bootstrap_test.go`
reports, and after how long. The test needs the API server of the test environment, which the
development shell provides:

```sh
nix develop -c go test ./pkg/controllers \
  -run 'TestAnUnknownCertificateAtAnInstalledMachine$' 2>&1 | tail -5
```

??? success "The failure"

    ```text
    --- FAIL: TestAnUnknownCertificateAtAnInstalledMachine (33.88s)
        bootstrap_test.go:193: context deadline exceeded: Machine n1: phase Installing
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-controller/pkg/controllers	33.931s
    FAIL
    ```

    The test gives the Machine `n1` a root hash in its status, as a read of an installed node
    does, and puts a node in maintenance mode with a Bootstrap CA at its address. With the guard,
    the Machine turns `Unreachable` with the reason `UnknownIdentity` and the node gets no
    install until the test sets `spec.fingerprint`. Without it, the reconciler pins the unknown
    certificate on first use and installs, so the test waits in vain for `Unreachable`. Undo the
    change before you go on.

To watch a Machine pass these phases on real nodes, follow the
[quick start](../../get-started/quick-start.md). That needs a Kubernetes cluster and two machines
that boot the installer.

## Next

[Runs and the Lease](runs-and-the-lease.md) is chapter 3. It starts where this chapter ends: a
Machine whose `UpToDate` is `False`, or a node that has not joined, and the run that changes it.

To go deeper from here:

- [Machines](../machines.md) is the full account of reads, installs and trust.
- [Bootstrap clients](../bootstrap-clients.md) describes what the controller presents to an image
  with a Bootstrap CA.
- [Rotation and revocation](https://chalkos.dev/how-it-works/course/rotation-and-revocation/), a
  deep dive of the chalkos course, explains the trust bundle's lists and what moves the trust
  generation.
