---
title: "Maintenance jobs"
description: "The maintenance jobs the chalkos controller runs on an idle cluster: pending revocations and the renewal of due node certificates"
---

# Maintenance jobs

A maintenance job is work the controller does on a cluster that needs no run: it runs the
cluster's pending revocations, and renews the node certificates that are due. The controller runs
one when every node it reaches runs its desired image and config and the cluster needs no
bring-up. Neither job changes a node's image or config, and neither saves a run record. Each takes
a fencing token over the cluster's nodes under the cluster's [Lease](lease.md), which moves
`status.run.fence`, as any run does.

| Job | Runs | `Progressing` reason |
|---|---|---|
| `revocations` | The cluster's pending revocations, at most once every `--run-retry`. | `PendingRevocations` |
| `renew` | The renewal of due node certificates, on clusters whose nodes do not renew their certificates themselves. | `CertificatesDue` |

```text
$ kubectl get cluster site -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
renewing the node certificates of node2 and node3, which are due
$ kubectl events -n chalkos --for cluster.fleet.chalkos.dev/site
LAST SEEN   TYPE     REASON         OBJECT         MESSAGE
40s         Normal   RunStarted     Cluster/site   renewing the node certificates of node2 and node3
31s         Normal   RunSucceeded   Cluster/site   renewed the node certificates of node2 and node3
```

A maintenance job that fails gets a `RunFailed` event and is tried again after `--run-retry`.
Neither job runs on a [paused](pause.md) cluster, nor while an [Operation](operations.md) of the
cluster waits for its Lease.

[Operations and maintenance jobs](course/operations-and-maintenance-jobs.md), a chapter of the
course, shows these jobs beside the controller's runs in a figure to explore.

## Pending revocations

A flavor can take part in a revocation, as the Kubernetes flavor does for a retired name. When its
revoke phase fails, the store keeps the revocation pending, and the Cluster's
`status.trust.pending` lists it. The lists are written and pushed to the nodes all the same. Every
later run and Operation of the cluster runs the pending revocations first, and the job
`revocations` runs them when nothing else runs.

## Node certificates

A node's certificate is due for renewal two thirds into its lifetime. The controller reads that
time into the Machine's `status.os.certificateRenewAt`, next to `certificateNotAfter`, and renews
due certificates by itself:

- A delivery or an upgrade renews the certificate of each node it changes that is due.
- When nothing else runs, the job `renew` renews the due certificates of the unlocked nodes the
  controller reaches. It renews a node only once the controller read the node after the last
  renewal ended.

```text
$ kubectl get cmach -n chalkos -o custom-columns=NAME:.metadata.name,RENEW-AT:.status.os.certificateRenewAt
NAME    RENEW-AT
node1   2027-08-07T18:00:00Z
node2   2026-12-09T08:12:40Z
```

The job leaves alone a cluster whose nodes renew their certificates themselves, as the Kubernetes
flavor's do. A `renew` [Operation](operations.md#renewing-node-certificates) renews certificates at
once, of some nodes or of all.

The controller reaches a node with a check of its certificate's dates, so a node whose certificate
has expired needs `chalkctl node renew`, run as
[Working on a cluster with chalkctl](pause.md#working-on-a-cluster-with-chalkctl) describes.
