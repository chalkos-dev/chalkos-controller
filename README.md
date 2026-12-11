# chalkos-controller

chalkos-controller is a Kubernetes controller that runs [chalkos](https://chalkos.dev/) clusters
from Kubernetes objects. It keeps each cluster's secrets in a Kubernetes Secret, installs nodes
that wait in maintenance mode, delivers config and upgrades images, runs rotations, revocations and
node removals as Operations, and provisions machines and load balancers through ProvisionClasses.

The documentation is at [controller.chalkos.dev](https://controller.chalkos.dev/).

## Install

<!-- x-release-please-start-version -->
```sh
kubectl apply -f https://github.com/chalkos-dev/chalkos-controller/releases/download/v0.6.3/install.yaml
# or
helm install chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller --version 0.6.3 --namespace chalkos-system --create-namespace
```
<!-- x-release-please-end -->

[Install](https://controller.chalkos.dev/get-started/install/) describes both, and the
[Quick start](https://controller.chalkos.dev/get-started/quick-start/) runs a first cluster.

## Verify a release

The release workflow signs the image, the Helm chart and each asset with cosign, keyless, and
attests their provenance and the SBOM. The release notes list the digests and the commands; for
`install.yaml`:

```sh
cosign verify-blob install.yaml --bundle install.yaml.sigstore.json \
  --certificate-identity https://github.com/chalkos-dev/chalkos-controller/.github/workflows/release.yml@refs/heads/main \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
gh attestation verify install.yaml --repo chalkos-dev/chalkos-controller
```

[Verify the release](https://controller.chalkos.dev/get-started/install/#verify-the-release)
covers the image and the chart.

## Contributing

[CONTRIBUTING.md](CONTRIBUTING.md) has the rules for commits and pull requests, and
[Contribute](https://controller.chalkos.dev/contribute/develop/) describes how to build, test and
release. Report security issues as [SECURITY.md](SECURITY.md) describes.

## Licence

chalkos-controller is licensed under the [Apache License 2.0](LICENSE). [NOTICE](NOTICE) says more.
