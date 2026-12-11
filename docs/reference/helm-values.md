---
title: "Helm values"
description: "The values of the chalkos-controller Helm chart, with their defaults"
---

# Helm values

The chart `oci://ghcr.io/chalkos-dev/charts/chalkos-controller` takes these values.
`helm show values` prints them with their defaults:

<!-- x-release-please-start-version -->
```sh
helm show values oci://ghcr.io/chalkos-dev/charts/chalkos-controller --version 0.6.3
```
<!-- x-release-please-end -->

| Value | Default | What it does |
|---|---|---|
| `image.repository` | `ghcr.io/chalkos-dev/chalkos-controller` | The controller's image. |
| `image.tag` | the release's tag, `v<appVersion>` | The image's tag. |
| `image.digest` | the digest the release pushed | Pins the image to a digest. Set it to `""` to run an image by its tag alone. |
| `image.pullPolicy` | Kubernetes' default | The container's `imagePullPolicy`. |
| `imagePullSecrets` | `[]` | Pull secrets of the pod. |
| `namespace.create` | `false` | Renders the release's namespace with the restricted Pod Security Standard label, as `install.yaml` does, for `helm template`. Leave it off with `helm install`, which needs the namespace before it creates any object: use `--create-namespace` or an existing namespace. |
| `leaderElect` | `true` | `--leader-elect`. Turn it off only for local development. |
| `metrics.enabled`, `metrics.port` | `false`, `8080` | Serves the controller-runtime metrics on the port, over plain HTTP. |
| `extraArgs` | `[]` | More [flags](flags.md) of the controller, such as `--machine-concurrency=8`. |
| `resources` | 100m CPU and 128Mi requested, 512Mi limit | The container's resources. |
| `podSecurityContext`, `securityContext` | those of `install.yaml` | The pod's and the container's security contexts: user 65532, a read-only root filesystem, no capabilities. |
| `podAnnotations`, `podLabels` | none | Extra annotations and labels of the pod. |
| `nodeSelector`, `tolerations`, `affinity` | none | Where the pod runs. |

A Deployment with more flags:

```yaml
# values.yaml
extraArgs:
  - --machine-concurrency=8
  - --zap-log-level=debug
metrics:
  enabled: true
```

```sh
helm upgrade chalkos-controller oci://ghcr.io/chalkos-dev/charts/chalkos-controller \
  --version 0.6.3 --namespace chalkos-system -f values.yaml # x-release-please-version
```
