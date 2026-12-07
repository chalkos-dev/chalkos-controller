# chalkos-controller

chalkos-controller will be a Kubernetes controller that manages fleets of
[chalkos](https://github.com/chalkos-dev/chalkos) nodes. It is in development. The repository has
the `fleet.chalkos.dev/v1alpha1` API in `api/`, its CRDs in `config/crd/`, and a controller in `cmd/chalkos-controller` that
builds the fleet of a namespace from its objects, creates the Machines of pools' inline machines
and writes each machine's desired config version. It does not reach nodes yet.

The documentation is at [controller.chalkos.dev](https://controller.chalkos.dev/), built from
`docs/` with `nix build .#docs`.

## Build and test

```text
nix build                     # the chalkos-controller program
nix flake check               # the Go tests, the lint, the generated files and the strict docs build
nix develop -c go test ./...  # the Go tests alone
nix run .#generate            # the deepcopy code, the CRDs and the RBAC, after a change to api/ or a marker
```

The Go tests include an envtest suite that runs kube-apiserver and etcd from nixpkgs. The
development shell sets `KUBEBUILDER_ASSETS` to their directory. The `generated` check fails when
the deepcopy code, the CRDs or the RBAC differ from what `nix run .#generate` writes.

`flake.nix` pins chalkos to a commit; the controller builds with its Go toolchain and its docs
theme. `go.mod` requires the same commit, and the `lint` check fails when they differ.

## Licence

chalkos-controller is licensed under the [Apache License 2.0](LICENSE). [NOTICE](NOTICE) says more.

## Releases

release-please cuts the releases from the Conventional Commits on main. On each push to main, the
`release` workflow opens or updates a draft release pull request with the next version and its
changelog. A maintainer marks it ready for review and merges it, and release-please then tags the
release, `vX.Y.Z`, and creates its GitHub release. `version.nix` holds the version, which
release-please sets.
