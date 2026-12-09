---
title: "Install the controller"
description: "How to install chalkos-controller from a release's install.yaml, verify its image, and run a local build in kind"
---

# Install the controller

Each release publishes the controller's image, `ghcr.io/chalkos-dev/chalkos-controller`, tagged
with the release's version, and the asset `install.yaml`, which installs everything the
controller needs. `install.yaml` names the image by its tag and its digest, so the cluster runs
the image the release built.

## Install a release

Apply the release's `install.yaml`:

```console
$ kubectl apply -f https://github.com/chalkos-dev/chalkos-controller/releases/download/v0.1.0/install.yaml
namespace/chalkos-system created
customresourcedefinition.apiextensions.k8s.io/clusters.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/machineconfigs.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/machinepools.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/machines.fleet.chalkos.dev created
customresourcedefinition.apiextensions.k8s.io/operations.fleet.chalkos.dev created
serviceaccount/chalkos-controller created
clusterrole.rbac.authorization.k8s.io/chalkos-controller created
clusterrolebinding.rbac.authorization.k8s.io/chalkos-controller created
deployment.apps/chalkos-controller created
validatingadmissionpolicy.admissionregistration.k8s.io/operations.fleet.chalkos.dev created
validatingadmissionpolicybinding.admissionregistration.k8s.io/operations.fleet.chalkos.dev created
$ kubectl -n chalkos-system rollout status deployment/chalkos-controller
deployment "chalkos-controller" successfully rolled out
```

Replace `v0.1.0` with the release you want. Applying a newer release's `install.yaml` upgrades the
controller and its CRDs in place.

`install.yaml` creates:

| Object | What it does |
|---|---|
| Namespace `chalkos-system` | Holds the controller. It enforces the restricted Pod Security Standard. |
| The CRDs of `fleet.chalkos.dev` | The kinds that [Kinds](kinds.md) describes. |
| ServiceAccount, ClusterRole and ClusterRoleBinding `chalkos-controller` | The controller's rights. The ClusterRole covers the Leases of leader election and of the clusters' runs. |
| ValidatingAdmissionPolicy and its binding `operations.fleet.chalkos.dev` | Lets a user create an Operation only of a kind RBAC grants them; [Who may run what](operations.md#who-may-run-what) describes it. |
| Deployment `chalkos-controller` | One replica with `--leader-elect`. It runs as the user 65532 on a read-only root filesystem, and serves its health and readiness probes on port 8081. |

The image holds the static controller binary and the CA certificates, nothing else.

## Verify the release

The release workflow signs the image and each asset with cosign, keyless, and attests their
provenance. The release notes list the image's digest and these commands with the release's
values:

```sh
cosign verify ghcr.io/chalkos-dev/chalkos-controller@sha256:<digest> \
  --certificate-identity https://github.com/chalkos-dev/chalkos-controller/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
cosign verify-blob install.yaml --bundle install.yaml.sigstore.json \
  --certificate-identity https://github.com/chalkos-dev/chalkos-controller/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify install.yaml --repo chalkos-dev/chalkos-controller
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
`ghcr.io/chalkos-dev/chalkos-controller:v0.1.0`, so `kubectl apply -k config/default` runs the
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
docker tag ghcr.io/chalkos-dev/chalkos-controller:v0.1.0 localhost/chalkos-controller:dev
kind load docker-image localhost/chalkos-controller:dev
kubectl apply -k dev
```

`nix build .#install` renders `install.yaml` as a release does: `result/install.yaml` names the
image by its tag and the digest of the local archive, and `result/digest` holds the digest.
