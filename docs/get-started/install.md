---
title: "Install"
description: "How to install chalkos-controller from a release's install.yaml or its Helm chart, verify its image, and run a local build in kind"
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
$ kubectl apply -f https://github.com/chalkos-dev/chalkos-controller/releases/download/v0.3.2/install.yaml # x-release-please-version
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

Replace `v0.3.2` with the release you want. Applying a newer release's `install.yaml` upgrades the <!-- x-release-please-version -->
controller and its CRDs in place.

`install.yaml` creates:

| Object | What it does |
|---|---|
| Namespace `chalkos-system` | Holds the controller. It enforces the restricted Pod Security Standard. |
| The CRDs of `fleet.chalkos.dev` | The kinds that [Kinds](../concepts/kinds.md) describes. |
| ServiceAccount, ClusterRole and ClusterRoleBinding `chalkos-controller` | The controller's rights. The ClusterRole covers the Leases of leader election and of the clusters' runs. |
| ClusterRole and ClusterRoleBinding `chalkos-controller-provision` | What ProvisionClasses make. The ClusterRole has no rules of its own: it aggregates every ClusterRole labelled `fleet.chalkos.dev/aggregate-to-controller: "true"`, such as those of the [example classes](../concepts/provisioning.md#how-to-apply-the-example-classes). |
| ValidatingAdmissionPolicy and its binding `operations.fleet.chalkos.dev` | Lets a user create an Operation only of a kind RBAC grants them; [Who may run what](../concepts/operations.md#who-may-run-what) describes it. |
| Deployment `chalkos-controller` | One replica with `--leader-elect`. It runs as the user 65532 on a read-only root filesystem, and serves its health and readiness probes on port 8081. |

The image holds the static controller binary and the CA certificates, nothing else.

## Install with Helm

The chart's version is the release's version without the `v`. Install it into the namespace
`chalkos-system`:

<!-- x-release-please-start-version -->
```console
$ helm install chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
    --version 0.3.2 --namespace chalkos-system --create-namespace
Pulled: ghcr.io/chalkos-dev/charts/chalkos-controller:0.3.2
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

Or let the chart create the namespace with the label. Leave out `--create-namespace` then, and
the namespace must not exist yet:

```sh
helm install chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
  --version 0.3.2 --namespace chalkos-system --set namespace.create=true # x-release-please-version
```

These values change the Deployment; `helm show values` lists them all with their defaults:

| Value | Default | What it does |
|---|---|---|
| `image.repository`, `image.tag`, `image.digest` | the release's image, by its tag and digest | The controller's image. Set `image.digest` to `""` to run an image by its tag alone. |
| `image.pullPolicy` | Kubernetes' default | The container's `imagePullPolicy`. |
| `leaderElect` | `true` | `--leader-elect`. Turn it off only for local development. |
| `metrics.enabled`, `metrics.port` | `false`, `8080` | Serves the controller-runtime metrics on the port, over plain HTTP. |
| `extraArgs` | `[]` | More flags of the controller, such as `--machine-concurrency=8`. |
| `resources` | 100m CPU and 128Mi requested, 512Mi limit | The container's resources. |
| `podSecurityContext`, `securityContext` | those of `install.yaml` | The pod's and the container's security contexts. |
| `nodeSelector`, `tolerations`, `affinity` | none | Where the pod runs. |

`helm upgrade` with a newer chart version upgrades the controller. Helm installs the CRDs from the
chart's `crds/` directory on the first install but never upgrades them, so apply a newer release's
CRDs before the upgrade:

<!-- x-release-please-start-version -->
```sh
helm show crds oci://ghcr.io/chalkos-dev/charts/chalkos-controller --version 0.3.2 |
  kubectl apply --server-side -f -
helm upgrade chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
  --version 0.3.2 --namespace chalkos-system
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
cosign verify ghcr.io/chalkos-dev/charts/chalkos-controller:0.3.2 \
  --certificate-identity https://github.com/chalkos-dev/chalkos-controller/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify oci://ghcr.io/chalkos-dev/charts/chalkos-controller:0.3.2 \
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

## Run a local build in kind

`nix build .#image` builds the image as a Docker image archive, tagged with the version of
`version.nix`. `kind load image-archive` loads it into a kind cluster's nodes:

```sh
nix build .#image
kind load image-archive result
kubectl apply -k config/default
```

`config/default` names the image by the same tag, such as
`ghcr.io/chalkos-dev/chalkos-controller:v0.3.2`, so `kubectl apply -k config/default` runs the <!-- x-release-please-version -->
loaded image. The Deployment pulls an image only when the node lacks it, so the kind node uses the
loaded one rather than the release's.

To run the image under another name or tag, set it in a kustomization of your own that builds on
`config/default`. This one runs `localhost/chalkos-controller:dev`, an image you have tagged and
loaded with docker:

```yaml
# dev/kustomization.yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - ../config/default
images:
  - name: ghcr.io/chalkos-dev/chalkos-controller
    newName: localhost/chalkos-controller
    newTag: dev
```

```sh
docker load -i result
docker tag ghcr.io/chalkos-dev/chalkos-controller:v0.3.2 localhost/chalkos-controller:dev # x-release-please-version
kind load docker-image localhost/chalkos-controller:dev
kubectl apply -k dev
```

`nix build .#install` renders `install.yaml` as a release does: `result/install.yaml` names the
image by its tag and the digest of the local archive, and `result/digest` holds the digest.
`nix build .#chart` packages the chart the same way, as
`result/chalkos-controller-<version>.tgz`. The chart in `charts/chalkos-controller` names the
image by its tag alone, so `helm install chalkos-controller charts/chalkos-controller` runs a
loaded image as `kubectl apply -k config/default` does.
