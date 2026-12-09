---
title: "Change the API"
description: "Where the Go types of the fleet.chalkos.dev kinds live, and how a change to them reaches chalkos-controller's CRDs and API reference"
---

# Change the API

The Go types of the `fleet.chalkos.dev` kinds live in two packages:

- The kinds a cluster's config is built from, such as `Cluster`, `MachinePool`, `Machine` and
  `Endpoint`, live in chalkos, in
  [`pkg/fleet/v1alpha1`](https://github.com/chalkos-dev/chalkos/tree/main/pkg/fleet/v1alpha1), so
  that chalkctl and the controller read the same objects.
- The kinds only the controller reads, `ProvisionClass` and `Provision`, live here, in
  `pkg/api/v1alpha1`. Change their types and kubebuilder markers, then run `nix run .#generate`,
  which writes their deepcopy code, the CRDs and the API reference.

The controller generates its CRDs and the API reference from both packages, chalkos's at the
version `go.mod` requires. A change to chalkos's kinds takes three steps:

1. In chalkos, change the types and their kubebuilder markers, run `nix run .#generate` there to
   write the deepcopy code, and merge the change.
2. Wait for a chalkos release, or take the merge commit's pseudo-version.
3. In this repository, move `go.mod` and the `chalkos` input of `flake.nix` to that version
   together, as the `lint` check compares them:

   ```sh
   nix develop -c go get github.com/chalkos-dev/chalkos@<tag-or-commit>
   # set inputs.chalkos.url in flake.nix to the same tag or commit
   nix flake lock
   .github/scripts/vendor-hash.sh
   nix run .#generate
   ```

   `nix run .#generate` writes the CRDs (`config/crd/`), the RBAC (`config/rbac/`) and the API
   reference (`docs/reference/api.md`). Commit them with the bump; the `generated` check fails
   when they are stale.

`flake.nix` pins chalkos to a commit; the controller builds with its Go toolchain and its docs
theme. `go.mod` requires the same commit, and the `lint` check fails when they differ.
