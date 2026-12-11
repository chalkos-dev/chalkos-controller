---
title: "Releases"
description: "How release-please cuts chalkos-controller releases and what the release workflow publishes"
---

# Releases

release-please cuts the releases from the Conventional Commits on main. On each push to main, the
`release` workflow opens or updates a draft release pull request with the next version and its
changelog. A maintainer merges it as [Merge the release pull
request](#merge-the-release-pull-request) describes, and release-please then tags the release,
`vX.Y.Z`, and creates its GitHub release. `version.nix` holds the version, which release-please
sets, as it sets the image's tag in `config/manager/manager.yaml` and the chart's version in
`charts/chalkos-controller/Chart.yaml`. It also moves the versions in the pages of this site that
`release-please-config.json` lists, on the lines that carry an `x-release-please-version` marker or
sit between `x-release-please-start-version` and `x-release-please-end`. The same workflow run then
pushes the image to ghcr.io, signs it with cosign, attests its provenance and its SBOM, pushes the
Helm chart to `oci://ghcr.io/chalkos-dev/charts` and signs and attests it, and uploads
`install.yaml` and the SBOM to the release. Started by hand, the workflow does a dry run by default:
it builds the image, the chart and the assets and publishes nothing.

GitHub creates the packages `ghcr.io/chalkos-dev/chalkos-controller` and
`ghcr.io/chalkos-dev/charts/chalkos-controller` as private on their first push, and the workflow's
token cannot change their visibility. After the first published release, a maintainer makes each
package public once in its package settings and connects it to this repository there, so that
clusters pull the image and users install the chart without credentials.

[Install](../get-started/install.md#verify-the-release) describes how to verify what a release
published.

## Merge the release pull request

To release:

1. Wait until main has settled: nothing more is about to merge, and the `release` workflow's run
   for main's latest commit has completed and rebuilt the release pull request.
2. Tick the box "main has settled" at the end of the pull request's description, and mark the pull
   request ready for review.
3. Merge it once `result` passes.

The CI job `release-pr` fails unless the box is ticked, the pull request holds one commit,
release-please's, on main's latest commit, and the `release` workflow's run for that commit has
completed. Each push to main rebuilds the pull request and clears the box, so tick it again once
that run has completed. Do not press Update branch: its merge commit holds none of the release's
changes, and `release-pr` refuses it.

## chalkos releases

The controller is pinned to a chalkos release: `go.mod` requires it and the flake input `chalkos`
names its tag, and the two move together. When chalkos publishes a release, its release workflow
sends the repository dispatch `upstream-release` here. The workflow `bump-upstream.yml` then runs
`.github/scripts/bump-upstream.sh`. The script moves `go.mod`, `go.sum`, the flake input,
`flake.lock` and the vendor hash to the release and writes the generated files again with
`nix run .#generate`. The workflow opens the pull request `deps: update chalkos to <tag>` from
the branch `deps/chalkos-<tag>`, labelled `dependencies`, and closes the pull request of an older
chalkos release that is still open. A maintainer reviews and merges it, adding `e2e` when the
release warrants the end-to-end test. The `deps:` type makes release-please release the
controller.

The Go release comes with chalkos. The development shell and the Nix builds use the Go that the
pinned chalkos builds with, and Renovate leaves the `go` directive of go.mod alone.
`bump-upstream.sh` pins the flake input before it runs `go get`, so when a chalkos release
requires a newer Go, `go get` runs with that Go and raises the `go` directive to match. Do not
raise the directive ahead of chalkos: the Nix builds run with `GOTOOLCHAIN=local` and fail with
`go: go.mod requires go >= 1.27.5 (running go 1.27.4; GOTOOLCHAIN=local)`.

When a dispatch was lost, or to make the pull request again, start the workflow by hand. An
empty tag takes chalkos's newest release:

```sh
gh workflow run bump-upstream.yml -f dependency=chalkos -f tag=v0.32.0
```

Renovate, the Mend app, updates every other dependency each Monday. It leaves chalkos alone, so
no second pull request competes with the workflow's. It moves the chalkos-k8s release of the
end-to-end test and the KubeVirt guide, as [Develop](develop.md) describes. Branch protection does
not require branches to be up to date with main, so Renovate rebases its branches only when they
conflict with main.
