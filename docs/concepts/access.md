---
title: "Access"
description: "Who can read a cluster's secrets store, how to confine the chalkos controller to its namespaces, and who may create which kind of Operation"
---

# Access

Three things decide who can change a chalkos cluster through the controller: who can read the
cluster's secrets store, which namespaces the controller's own rights reach, and which kinds of
Operation a user may create. This page describes each.

[The secrets store and access](course/the-secrets-store-and-access.md), a chapter of the course,
shows the Secrets of a cluster's namespace and who reads or writes each, in a figure to explore.

## Who can read the secrets store

The [secrets store](clusters.md#the-secrets-store) holds the cluster CA's key. Whoever can read the
Secret can install and administer every node of the cluster, so grant `get` on it to the controller
and the cluster's administrators alone. The controller reads it with a `get` each time a reconcile
needs it. It neither lists, watches nor caches Secrets, and never writes a value from the store
into a status, an event or a log.

A Secret that the Cluster's `spec.bootstrapClients` names holds a client certificate that installs
machines; grant `get` on it to the controller and the image builders alone, as
[Bootstrap clients](bootstrap-clients.md#replacing-a-bootstrap-client) describes. The output
Secrets of a flavor operation, such as a kubeconfig, grant what the output grants; give `get` on
them to whoever asked for the output.

## Confining the controller to its namespaces

The controller's ClusterRole in `config/rbac/` grants `get`, `create` and `update` on Secrets.
With `get`, the controller can read any Secret whose name it knows in a namespace its binding
reaches. Bound with a ClusterRoleBinding, as `install.yaml` binds it, that holds in every
namespace: a rule's `resourceNames` cannot name `<cluster>-secrets` for every cluster, and
`create` takes no resource name at all. To confine the controller to the namespaces of its
clusters, bind the ClusterRole with a RoleBinding in each of them instead:

```sh
kubectl create rolebinding chalkos-controller -n chalkos \
  --clusterrole=chalkos-controller --serviceaccount=chalkos-system:chalkos-controller
```

The controller still lists and watches the `fleet.chalkos.dev` kinds in every namespace. For that,
copy those rules into a ClusterRole of their own and bind it with a ClusterRoleBinding.

Inside a namespace, the controller reads Secrets for whoever can change a cluster's config
documents, as in a MachineConfig. A `kubernetes://` source names any Secret of the namespace, apart
from a secrets store or a bootstrap client. The controller reads that Secret and delivers the value
to the node in its config, as
[Secret values from Kubernetes Secrets](clusters.md#secret-values-from-kubernetes-secrets)
describes. Keep a Secret that those users must not read in another namespace.

What ProvisionClasses make is granted separately, through the aggregated ClusterRole
`chalkos-controller-provision`, as [Provisioning](provisioning.md#how-to-write-a-class) describes.
A class cannot read a Secret through an `externalRef`, whatever that ClusterRole grants.

## Who may run what

RBAC grants `create` on `operations`, which lets a user create Operations of every kind. The
ValidatingAdmissionPolicy in `config/policy/` narrows that per kind. It asks the API server's
authorizer whether the user may `create` the virtual subresource of the Operation's kind:

| Kind | Subresource |
|---|---|
| `rotate`, `revoke`, `retire`, `unrevoke`, `prune-revoked`, `remove`, `renew`, `disrupt` | `operations/core.<kind>` |
| a flavor operation `<flavor>/<operation>` | `operations/<flavor>.<operation>`, as `operations/k8s.kubeconfig` |

A release's `install.yaml` and the Helm chart install the policy with the CRDs and the controller;
[Install](../get-started/install.md) describes them.

The API server has no such subresources. A Role names them for the policy to check:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: rotator, namespace: chalkos}
rules:
  - apiGroups: [fleet.chalkos.dev]
    resources: [operations]
    verbs: [create, get, list, watch, patch]
  - apiGroups: [fleet.chalkos.dev]
    resources: [operations/core.rotate, operations/core.renew]
    verbs: [create]
```

The policy checks every create, and every update that changes the spec, so setting `finishNow`
needs `operations/core.rotate` as well. A user without the subresource is refused:

```text
$ kubectl --as carol create -f site-retire-node7.yaml
Error from server (Forbidden): error when creating "site-retire-node7.yaml": operations.fleet.chalkos.dev "site-retire-node7" is forbidden: ValidatingAdmissionPolicy 'operations.fleet.chalkos.dev' with binding 'operations.fleet.chalkos.dev' denied request: user carol may not create operations/core.retire in namespace chalkos
```

The controller's ClusterRole in `config/rbac/` grants `operations/core.remove`,
`operations/core.retire` and `operations/core.disrupt`, for the removals, retirements and
disruptions it creates. Without the policy,
nothing checks the kind.
