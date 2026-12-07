# chalkos-controller

chalkos-controller will be a Kubernetes controller that manages fleets of
[chalkos](https://github.com/chalkos-dev/chalkos) nodes. Its design is not decided yet, so the
repository holds a skeleton: a `chalkos-controller` program that prints its version, the flake
that builds and checks it, CI, releases and the documentation site. It has no API types,
controllers or CRDs.

The documentation is at [controller.chalkos.dev](https://controller.chalkos.dev/), built from
`docs/` with `nix build .#docs`.

## Build and test

```text
nix build                     # the chalkos-controller program
nix flake check               # the Go tests, the lint and the strict docs build
nix develop -c go test ./...  # the Go tests alone
```

`flake.nix` pins chalkos to a commit; the controller builds with its Go toolchain and its docs
theme. Once `go.mod` requires chalkos, it requires the same commit, and the `lint` check fails when
they differ.

## Licence

chalkos-controller is licensed under the [Apache License 2.0](LICENSE). [NOTICE](NOTICE) says more.

## Releases

release-please cuts the releases from the Conventional Commits on main. On each push to main, the
`release` workflow opens or updates a draft release pull request with the next version and its
changelog. A maintainer marks it ready for review and merges it, and release-please then tags the
release, `vX.Y.Z`, and creates its GitHub release. `version.nix` holds the version, which
release-please sets.
