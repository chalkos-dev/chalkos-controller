---
title: "Flags"
description: "Every command-line flag of chalkos-controller, with its default and what it sets"
---

# Flags

The controller takes these flags. `install.yaml` and the Helm chart set `--leader-elect`, and the
chart sets `--metrics-bind-address` from its `metrics` values; the chart's `extraArgs` value adds
any other, as [Helm values](helm-values.md) describes.

| Flag | Default | Meaning |
|---|---|---|
| `--version` | `false` | Print the controller's version and exit. |
| `--leader-elect` | `true` | Elect a leader among the controller's replicas, so that one of them acts. |
| `--metrics-bind-address` | `0` | The address of the controller-runtime metrics endpoint, served over plain HTTP, such as `:8080`. `0` turns it off. |
| `--health-probe-bind-address` | `:8081` | The address of the liveness and readiness probes, `/healthz` and `/readyz`. |
| `--retry-interval` | `30s` | How soon the controller tries again what it could not do: read an image or a secrets store, compile a ProvisionClass whose kinds are not served, check a class that is not permitted, or install a node after a passing failure. |
| `--observe-interval` | `2m` | How often the controller reads an installed node's status, reconciles a cluster without a change, and reads the tags of its images. It also caps the backoff of an unreachable node and of a failed install. |
| `--node-call-timeout` | `10s` | How long one read of a node's status, or reaching a node to install it, may take. |
| `--install-timeout` | `30m` | How long one install may take, the node's pull of its image included. |
| `--machine-concurrency` | `4` | How many Machines, and how many Clusters, the controller works on at once. |
| `--run-lease-duration` | `1m` | How long a cluster's [Lease](../concepts/lease.md) holds after each renewal. The controller renews it every third of this, and tries a Lease another executor holds again every half of it. |
| `--run-retry` | `5m` | How long the controller waits before it resumes a run that failed, paused or was fenced out, starts again a run that failed to start or was refused on a degraded cluster, tries a failed Operation attempt or refresh again, or runs the maintenance job `revocations` again. |
| `--run-poll` | `3s` | How often a run looks at a node it waits for, such as one that reboots. |
| `--operation-timeout` | `10m` | How long a rotation waits for one node to confirm a phase, as `chalkctl rotate --timeout`. |
| `--disruption-overdue` | `1h` | How long a disruption may stay `Approved` before the controller records the warning `DisruptionOverdue`. The controller keeps waiting after that, since it cannot undo an interruption. |
| `--operation-history` | `168h` | How long the controller keeps the Operations it created itself, such as a Machine's removal, once they finished. |
| `--provision-resync` | `1m` | How often the controller evaluates a Provision whose `Ready` condition is `True`; a change of an object its class reads evaluates it at once, provided the class's ClusterRole grants `watch` on that object's kind; otherwise the resync is the only trigger. |

The controller also takes controller-runtime's logging flags, such as `--zap-log-level` and
`--zap-devel`.

## Leader election

Leader election is on by default, so one replica of the controller or several can run, and only
the leader acts. Turn it off with `--leader-elect=false` only for local development, with a single
controller running. Outside a cluster, the controller finds no namespace for its leader Lease and
does not start. A cluster's Lease keeps two replicas without leader election from running one
cluster at once, but their other reconcilers, such as installs, would still race.
