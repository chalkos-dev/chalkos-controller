# chalkos-controller

chalkos-controller will be a Kubernetes controller that manages clusters of
[chalkos](https://github.com/chalkos-dev/chalkos) nodes. It is in development. The repository has
the CRDs of the `fleet.chalkos.dev/v1alpha1` API in `config/crd/`, the admission policy that
checks who may create which kind of Operation in `config/policy/`, and a controller in
`cmd/chalkos-controller` that builds each Cluster from the objects that name it, creates the
Machines of pools' inline machines and writes each machine's desired config version. It keeps
each cluster's secrets in a Kubernetes Secret, reads every installed node's status into its
Machine, installs nodes that wait in maintenance mode, and delivers config and upgrades images.
It runs Operations: rotations, revocations, node removals, certificate renewals and flavor
operations, each on one cluster. The API's Go types
are in chalkos, in the package
[`pkg/fleet/v1alpha1`](https://github.com/chalkos-dev/chalkos/tree/main/pkg/fleet/v1alpha1), so that
chalkctl reads the same objects.

The documentation is at [controller.chalkos.dev](https://controller.chalkos.dev/), built from
`docs/` with `nix build .#docs`.

## Install

Each release publishes the image `ghcr.io/chalkos-dev/chalkos-controller:vX.Y.Z`, signed with
cosign, and the asset `install.yaml`, which installs the CRDs, the RBAC, the admission policy and
the controller in the namespace `chalkos-system`:

```sh
kubectl apply -f https://github.com/chalkos-dev/chalkos-controller/releases/download/vX.Y.Z/install.yaml
```

The Helm chart installs the same objects:

```sh
helm install chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
  --version X.Y.Z --namespace chalkos-system --create-namespace
```

`config/default` is the same install as a kustomization, for `kubectl apply -k`.
[Install the controller](https://controller.chalkos.dev/install/) describes how to verify a release
and how to run a local build in kind.

## Build and test

```text
nix build                     # the chalkos-controller program
nix build .#image             # the container image, as a Docker image archive
nix build .#install           # install.yaml, with the image pinned by its digest
nix build .#chart             # the Helm chart's package, with the image pinned by its digest
nix flake check               # the Go tests, the lint, the generated files, the strict docs build,
                              # the image, install.yaml, the Helm chart, the example classes and the SBOM
nix develop -c go test ./...  # the Go tests alone
nix run .#generate            # the CRDs, the RBAC and the API reference, after a chalkos bump or a marker change
```

The Go tests include an envtest suite that runs kube-apiserver and etcd from nixpkgs. The
development shell sets `KUBEBUILDER_ASSETS` to their directory. The `generated` check fails when
the CRDs, the RBAC or the API reference (`docs/reference/api.md`) differ from what
`nix run .#generate` writes.

`flake.nix` pins chalkos to a commit; the controller builds with its Go toolchain and its docs
theme. `go.mod` requires the same commit, and the `lint` check fails when they differ.

## Licence

chalkos-controller is licensed under the [Apache License 2.0](LICENSE). [NOTICE](NOTICE) says more.

## Releases

release-please cuts the releases from the Conventional Commits on main. On each push to main, the
`release` workflow opens or updates a draft release pull request with the next version and its
changelog. A maintainer marks it ready for review and merges it, and release-please then tags the
release, `vX.Y.Z`, and creates its GitHub release. `version.nix` holds the version, which
release-please sets, as it sets the image's tag in `config/manager/manager.yaml` and the chart's
version in `charts/chalkos-controller/Chart.yaml`. The same
workflow run then pushes the image to ghcr.io, signs it with cosign, attests its provenance and
its SBOM, pushes the Helm chart to `oci://ghcr.io/chalkos-dev/charts` and signs and attests it,
and uploads `install.yaml` and the SBOM to the release. Started by hand, the workflow
does a dry run by default: it builds the image, the chart and the assets and publishes nothing.

GitHub creates the packages `ghcr.io/chalkos-dev/chalkos-controller` and
`ghcr.io/chalkos-dev/charts/chalkos-controller` as private on their first push, and the workflow's
token cannot change their visibility. After the first published release, a maintainer makes each
package public once in its package settings and connects it to this repository there, so that
clusters pull the image and users install the chart without credentials.
