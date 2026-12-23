---
title: "Finish guards"
description: "How a rotation that the chalkos controller runs waits at its finish guards, how finishNow passes them, and how a rotation resumes after a failure"
---

# Finish guards

A finish guard is a condition that must hold before a rotation's finish drops the old value, such
as the expiry of the client certificates the old cluster CA issued. The guards come from chalkos and
from the cluster's flavor; chalkos's
[Follow a rotation](https://chalkos.dev/operate/rotations/#follow-a-rotation) describes them for
`chalkctl rotate`. The controller asks the guards, waits without holding the cluster, and reports
each guard on the Operation. [Operations](operations.md#rotations) describes how a rotation starts.

[Operations and maintenance jobs](course/operations-and-maintenance-jobs.md), a chapter of the
course, steps through a rotation whose finish waits for a guard.

## Guards

A rotation does not pause between phases. It runs from its begin through its refresh, and then its
finish waits while any of its guards holds. Three kinds of guard exist:

| Kind | Passes | Examples |
|---|---|---|
| `Time` | By itself, at `until` | `clientCertificates`: the old cluster CA's client certificates have expired; `finishAfter`: the time a descriptor declares after the switch |
| `Hook` | When the flavor's read hook answers OK | The Kubernetes flavor's `podsTrustCA` and `tokensCurrent` |
| `Outputs` | When every tracked output derived from the rotated materials is current again | `outputs`; see [Stale outputs](stale-outputs.md) |

At its guards the Operation turns `Paused` with reason `Guard`, and releases the cluster's Lease,
so the cluster's runs go on while it waits. `status.rotation.guards` lists the guards and
`status.rotation.asked` when the controller last asked them:

```text
$ kubectl get cop site-ca-2026 -n chalkos -o jsonpath='{.status.rotation}' | jq '{phase, applied, guards}'
{
  "phase": "refresh",
  "applied": true,
  "guards": [
    {
      "kind": "Time",
      "name": "clientCertificates",
      "overridable": true,
      "until": "2027-12-09T10:16:31Z",
      "reason": "the finish waits until 2027-12-09T10:16:31Z, when the last client certificate of the old cluster CA expires (longest certificate lifetime 8760h0m0s)"
    }
  ]
}
$ kubectl get cop site-ca-2026 -n chalkos -o jsonpath='{.status.conditions[?(@.type=="Progressing")].message}'
the finish waits for 1 guard: clientCertificates; set spec.rotate.finishNow to finish now
```

The controller steps the rotation again at the earliest `until` of a Time guard, and a minute after
it last asked for every other guard. Each time, the Operation wants the Lease again, so it queues
ahead of the cluster's runs while it asks. A Hook guard records the hook's last answer in
`answer`, such as `DENIED NEEDS_RESTART`. A guard with an expected duration that has held longer
than that is marked `overdue: true`, the reason turns `GuardOverdue`, and the Operation gets a
`GuardOverdue` warning event. The Outputs guard has no expected duration.

## Finishing now

`spec.rotate.finishNow: true` passes every guard marked `overridable`, as
`chalkctl rotate --finish-now` does. Set it after a leak of the old value's key, or when waiting
is not worth it. It can be set when the Operation is created, so the rotation runs to its end in
one go, or later:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Operation
metadata: {name: site-ca-leak, namespace: chalkos}
spec:
  clusterRef: {name: site}
  rotate: {target: ca, finishNow: true}
```

```text
$ kubectl patch cop site-ca-2026 -n chalkos --type merge -p '{"spec":{"rotate":{"finishNow":true}}}'
operation.fleet.chalkos.dev/site-ca-2026 patched
$ kubectl patch cop site-ca-2026 -n chalkos --type merge -p '{"spec":{"rotate":{"finishNow":false}}}'
The Operation "site-ca-2026" is invalid: spec.rotate: Invalid value: "object": finishNow cannot be unset once set
```

Once set, `finishNow` stays set, because the rotation may already have finished past a guard. A
guard that protects data is not overridable and still holds, such as the Kubernetes flavor's
`encryptedCurrent`, which keeps the old encryption key while etcd still holds objects encrypted
with it. What `finishNow` passes stops working at the finish: the old cluster CA's client
certificates, or the kubeconfigs not refreshed yet.

## Failures and resumes

What fails before the rotation begins ends the Operation `Failed`: a target the cluster's images
do not declare, or a rotation the store refuses to start. A node that does not answer, a store the
controller cannot read, or a lost Lease is tried again. Once the store records the rotation, it
cannot be abandoned: every failure sets `Paused` with reason `RetryWait`, and the controller steps
the rotation again after `--run-retry`.

The rotation's state lives in the cluster's secrets store, as with chalkctl, and the Cluster's
`status.trust.rotation` shows it. `status.rotation` on the Operation mirrors it. The rotation the
store records belongs to the oldest unfinished Operation that rotates its target:

- After a controller restart, that Operation goes on with the recorded rotation.
- A rotation that `chalkctl rotate` began is taken over by the first Operation of its target.
- A younger Operation of the same target waits for the older one, with reason `RotationRuns`, and
  starts a new rotation once that one ended.
- An Operation of another target waits while the store records a rotation, with reason
  `RotationRuns`. A cluster runs one rotation at a time.
- An Operation whose rotation the store no longer records, as after `chalkctl rotate --resume`
  finished it, ends `Succeeded` with reason `Ended`.
