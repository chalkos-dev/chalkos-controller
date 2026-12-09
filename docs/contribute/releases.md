---
title: "Releases"
description: "How release-please cuts chalkos-controller releases and what the release workflow publishes"
---

# Releases

release-please cuts the releases from the Conventional Commits on main. On each push to main, the
`release` workflow opens or updates a draft release pull request with the next version and its
changelog. A maintainer marks it ready for review and merges it, and release-please then tags the
release, `vX.Y.Z`, and creates its GitHub release. `version.nix` holds the version, which
release-please sets, as it sets the image's tag in `config/manager/manager.yaml` and the chart's
version in `charts/chalkos-controller/Chart.yaml`. It also moves the versions in the pages of this
site that `release-please-config.json` lists, on the lines that carry an `x-release-please-version`
marker or sit between `x-release-please-start-version` and `x-release-please-end`. The same
workflow run then pushes the image to ghcr.io, signs it with cosign, attests its provenance and
its SBOM, pushes the Helm chart to `oci://ghcr.io/chalkos-dev/charts` and signs and attests it,
and uploads `install.yaml` and the SBOM to the release. Started by hand, the workflow
does a dry run by default: it builds the image, the chart and the assets and publishes nothing.

GitHub creates the packages `ghcr.io/chalkos-dev/chalkos-controller` and
`ghcr.io/chalkos-dev/charts/chalkos-controller` as private on their first push, and the workflow's
token cannot change their visibility. After the first published release, a maintainer makes each
package public once in its package settings and connects it to this repository there, so that
clusters pull the image and users install the chart without credentials.

[Install](../get-started/install.md#verify-the-release) describes how to verify what a release
published.
