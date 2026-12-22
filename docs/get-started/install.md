---
title: "Install"
description: "How to install chalkos-controller from a release's install.yaml or its Helm chart, upgrade it, and verify the release"
---

# Install

Each release publishes the controller's image, `ghcr.io/chalkos-dev/chalkos-controller`, tagged
with the release's version, the asset `install.yaml`, which installs everything the controller
needs, and the Helm chart `oci://ghcr.io/chalkos-dev/charts/chalkos-controller`, which installs the
same objects. `install.yaml` and the chart name the image by its tag and its digest, so the
cluster runs the image the release built.

## Install a release

Apply the release's `install.yaml`:

```console
$ kubectl apply -f https://github.com/chalkos-dev/chalkos-controller/releases/download/v0.8.0/install.yaml # x-release-please-version
namespace/chalkos-system created
customresourcedefinition.apiextensions.k8s.io/clusters.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/endpoints.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/machineconfigs.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/machinepools.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/machines.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/operations.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/provisionclasses.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/provisions.fleet.chalkos.dev created
serviceaccount/chalkos-controller created
clusterrole.rbac.authorization.k8s.io/chalkos-controller created
clusterrole.rbac.authorization.k8s.io/chalkos-controller-provision created
clusterrolebinding.rbac.authorization.k8s.io/chalkos-controller created
clusterrolebinding.rbac.authorization.k8s.io/chalkos-controller-provision created
deployment.apps/chalkos-controller created
validatingadmissionpolicy.admissionregistration.k8s.io/operations.fleet.chalkos.dev created
validatingadmissionpolicybinding.admissionregistration.k8s.io/operations.fleet.chalkos.dev created
$ kubectl -n chalkos-system rollout status deployment/chalkos-controller
deployment "chalkos-controller" successfully rolled out
```

Replace `v0.8.0` with the release you want. Applying a newer release's `install.yaml` upgrades the <!-- x-release-please-version -->
controller and its CRDs in place.

`install.yaml` creates:

| Object | What it does |
|---|---|
| Namespace `chalkos-system` | Holds the controller. It enforces the restricted Pod Security Standard. |
| The CRDs of `fleet.chalkos.dev` | The kinds that [Kinds](../concepts/kinds.md) describes. |
| ServiceAccount, ClusterRole and ClusterRoleBinding `chalkos-controller` | The controller's rights. The ClusterRole covers the Leases of leader election and of the clusters' runs. |
| ClusterRole and ClusterRoleBinding `chalkos-controller-provision` | What ProvisionClasses make. The ClusterRole has no rules of its own: it aggregates every ClusterRole labelled `fleet.chalkos.dev/aggregate-to-controller: "true"`, such as those of the [example classes](../concepts/provisioning.md#classes-and-the-kinds-they-make). |
| ValidatingAdmissionPolicy and its binding `operations.fleet.chalkos.dev` | Lets a user create an Operation only of a kind RBAC grants them; [Access](../concepts/access.md#who-may-run-what) describes it. |
| Deployment `chalkos-controller` | One replica with `--leader-elect`. It runs as the user 65532 on a read-only root filesystem, and serves its health and readiness probes on port 8081. |

The image holds the static controller binary and the CA certificates, nothing else.

## Install with Helm

The chart's version is the release's version without the `v`. Install it into the namespace
`chalkos-system`:

<!-- x-release-please-start-version -->
```console
$ helm install chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
    --version 0.8.0 --namespace chalkos-system --create-namespace
Pulled: ghcr.io/chalkos-dev/charts/chalkos-controller:0.8.0
Digest: sha256:<digest>
NAME: chalkos-controller
NAMESPACE: chalkos-system
STATUS: deployed
REVISION: 1
$ kubectl -n chalkos-system rollout status deployment/chalkos-controller
deployment "chalkos-controller" successfully rolled out
```
<!-- x-release-please-end -->

The chart creates the objects in the table above, in the release's namespace. `--create-namespace`
creates a namespace without the restricted Pod Security Standard label that `install.yaml` sets.
Label it yourself:

```sh
kubectl label namespace chalkos-system pod-security.kubernetes.io/enforce=restricted
```

`helm install` stores the release in its namespace before it creates any object, so the namespace
must exist first. With `--set namespace.create=true` and without `--create-namespace`, the install
fails with `namespaces "chalkos-system" not found`. The value `namespace.create` is for
`helm template`, which renders the namespace with its label for `kubectl apply`:

<!-- x-release-please-start-version -->
```sh
helm template chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
  --version 0.8.0 --namespace chalkos-system --include-crds --set namespace.create=true |
  kubectl apply --server-side -f -
```
<!-- x-release-please-end -->

[Helm values](../reference/helm-values.md) lists the chart's values, such as `extraArgs` for more
[flags](../reference/flags.md) of the controller.

`helm upgrade` with a newer chart version upgrades the controller. Helm installs the CRDs from the
chart's `crds/` directory on the first install but never upgrades them, so apply a newer release's
CRDs before the upgrade. From v0.8.0 or older, first let the cluster's runs and disrupt Operations
finish, since the newer controller
[does not resume them](../concepts/runs.md#runs-of-an-older-controller):

<!-- x-release-please-start-version -->
```sh
helm show crds oci://ghcr.io/chalkos-dev/charts/chalkos-controller --version 0.8.0 |
  kubectl apply --server-side -f -
helm upgrade chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
  --version 0.8.0 --namespace chalkos-system
```
<!-- x-release-please-end -->

## Verify the release

The release workflow signs the image, the chart and each asset with cosign, keyless, and attests
their provenance. The release notes list the image's and the chart's digests and these commands
with the release's values:

```sh
cosign verify ghcr.io/chalkos-dev/chalkos-controller@sha256:<digest> \
  --certificate-identity https://github.com/chalkos-dev/chalkos-controller/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
cosign verify-blob install.yaml --bundle install.yaml.sigstore.json \
  --certificate-identity https://github.com/chalkos-dev/chalkos-controller/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify install.yaml --repo chalkos-dev/chalkos-controller
```

The chart is signed by its digest, which `helm install` and `helm pull` print. `cosign verify`
also takes the chart's tag, its version, and checks the digest the tag names now:

<!-- x-release-please-start-version -->
```sh
cosign verify ghcr.io/chalkos-dev/charts/chalkos-controller:0.8.0 \
  --certificate-identity https://github.com/chalkos-dev/chalkos-controller/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify oci://ghcr.io/chalkos-dev/charts/chalkos-controller:0.8.0 \
  --repo chalkos-dev/chalkos-controller
```
<!-- x-release-please-end -->

To install exactly the chart you verified, install it by its digest:

```sh
helm install chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller@sha256:<digest> \
  --namespace chalkos-system --create-namespace
```

The controller's binary has a CycloneDX SBOM. It is the release asset `chalkos-controller.cdx.json`
and an attestation on the image's digest, which
`cosign verify-attestation --type cyclonedx` finds.

## Install in an air gap

A cluster without a way out to `ghcr.io` installs the controller from a registry of its own, such
as the [cluster registry](https://k8s.chalkos.dev/k8s/cluster-registry/) of a chalkos-k8s
cluster. Copy the image and the chart into it from a host that reaches both, with skopeo and
`--preserve-digests`. The examples name the registry `registry.lab:5000`, keep the upstream path
under it, and give the client certificate that the registry asks for in `registry-certs/`. Nothing
copies images between the endpoints of a chalkos-k8s cluster registry, so repeat the copies for
each endpoint:

<!-- x-release-please-start-version -->
```sh
skopeo copy --all --preserve-digests --dest-cert-dir registry-certs \
  docker://ghcr.io/chalkos-dev/chalkos-controller:v0.8.0 \
  docker://registry.lab:5000/ghcr.io/chalkos-dev/chalkos-controller:v0.8.0
skopeo copy --preserve-digests --dest-cert-dir registry-certs \
  docker://ghcr.io/chalkos-dev/charts/chalkos-controller:0.8.0 \
  docker://registry.lab:5000/ghcr.io/chalkos-dev/charts/chalkos-controller:0.8.0
```
<!-- x-release-please-end -->

Copy the chart with skopeo, not with `helm pull` and `helm push`. `helm push` writes a new
manifest for the chart, so the copy gets another digest, and the release's cosign signature, which
names the digest, no longer matches it. In one run, the chart was `sha256:9a40a473…` on `ghcr.io`
and `sha256:f75bd54e…` after `helm push`; skopeo kept `sha256:9a40a473…`.

Install the chart from the registry. `helm install` takes the registry's client certificate and
CA:

<!-- x-release-please-start-version -->
```console
$ helm install chalkos-controller oci://registry.lab:5000/ghcr.io/chalkos-dev/charts/chalkos-controller \
    --version 0.8.0 --namespace chalkos-system --create-namespace \
    --cert-file registry-certs/client.cert --key-file registry-certs/client.key --ca-file registry-certs/ca.crt
Pulled: registry.lab:5000/ghcr.io/chalkos-dev/charts/chalkos-controller:0.8.0
Digest: sha256:<digest>
NAME: chalkos-controller
NAMESPACE: chalkos-system
STATUS: deployed
REVISION: 1
$ kubectl label namespace chalkos-system pod-security.kubernetes.io/enforce=restricted
namespace/chalkos-system labeled
$ kubectl -n chalkos-system rollout status deployment/chalkos-controller
deployment "chalkos-controller" successfully rolled out
```
<!-- x-release-please-end -->

The `Digest` line shows the chart's digest on `ghcr.io`, which skopeo kept: compare it with the
digest the release notes list and [Verify the release](#verify-the-release) checks.

The chart names the image `ghcr.io/chalkos-dev/chalkos-controller`, by its tag and digest. A
cluster whose container runtime mirrors `ghcr.io` to the registry, as a chalkos-k8s cluster
registry with `ghcr.io` in its `mirrors` does, pulls that name from the registry and needs no other
value. The pod's image ID shows the digest the runtime pulled, which is the release's:

```console
$ kubectl -n chalkos-system get pods -o jsonpath='{.items[0].status.containerStatuses[0].imageID}{"\n"}'
ghcr.io/chalkos-dev/chalkos-controller@sha256:<digest>
```

Without such a mirror, set `image.repository` to the copy. The chart keeps the release's digest
in `image.digest`, and skopeo kept the image's digest, so the pod still runs the image the release
built:

<!-- x-release-please-start-version -->
```sh
helm install chalkos-controller oci://registry.lab:5000/ghcr.io/chalkos-dev/charts/chalkos-controller \
  --version 0.8.0 --namespace chalkos-system --create-namespace \
  --cert-file registry-certs/client.cert --key-file registry-certs/client.key --ca-file registry-certs/ca.crt \
  --set image.repository=registry.lab:5000/ghcr.io/chalkos-dev/chalkos-controller
```
<!-- x-release-please-end -->

A registry that asks the nodes for credentials needs a pull secret too, which `imagePullSecrets`
names. [Helm values](../reference/helm-values.md) lists the image's values.
