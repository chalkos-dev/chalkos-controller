---
title: "Develop"
description: "Set up a development shell for chalkos-controller, run its tests and its end-to-end test, and run a local build in kind"
---

# Develop

chalkos-controller takes changes as pull requests against `main`, under the rules of
[CONTRIBUTING.md](https://github.com/chalkos-dev/chalkos-controller/blob/main/CONTRIBUTING.md). It
follows chalkos's conventions, which chalkos's [Contribute](https://chalkos.dev/contribute/) pages
describe in more detail.

## Set up

You need an x86-64 Linux machine with Nix and flakes enabled. The development shell has every
other tool:

```sh
git clone https://github.com/chalkos-dev/chalkos-controller
cd chalkos-controller
nix develop
```

## Build and test

```text
nix build                     # the chalkos-controller program
nix build .#image             # the container image, as a Docker image archive
nix build .#install           # install.yaml, with the image pinned by its digest
nix build .#chart             # the Helm chart's package, with the image pinned by its digest
nix build .#docs              # this site, built strictly
nix flake check               # the Go tests, the lint, the generated files, the strict docs build,
                              # the image, install.yaml, the Helm chart, the example classes and the SBOM
nix develop -c go test ./...  # the Go tests alone, with the envtest suite
nix run .#generate            # the deepcopy code, the CRDs, the RBAC, the chart's copies of both
                              # and the API reference
```

The envtest suite runs kube-apiserver and etcd from nixpkgs. The development shell sets
`KUBEBUILDER_ASSETS` to their directory. The first test that needs the API server starts it, so
tests that don't need it, such as `go test ./pkg/provision -run TestMembers`, run without it. A
test that needs it fails when `KUBEBUILDER_ASSETS` is not set. The `generated` check fails when the
deepcopy code of `pkg/api/v1alpha1`, the CRDs, the RBAC, their copies in the Helm chart
(`charts/chalkos-controller/`) or the API reference (`docs/reference/api.md`) differ from what
`nix run .#generate` writes.

After a change to an RBAC marker, run `nix run .#generate` and commit the RBAC it writes, with its
copy in the chart.

## Run the end-to-end test

The end-to-end test runs the controller in a kind cluster with KubeVirt and CDI, and lets it
provision a chalkos Kubernetes cluster of KubeVirt VMs through the example ProvisionClasses. It
needs Docker, `/dev/kvm`, about 10 GiB of free memory and 20 GB of free disk, and takes about
25 minutes:

```sh
nix run .#e2e                                # every test
nix run .#e2e -- -run TestProvisionedCluster # one test; the arguments go to go test
E2E_KEEP=1 nix run .#e2e                     # keep the kind cluster chalkos-e2e afterwards
E2E_UPGRADE=1 nix run .#e2e                  # start on the release before and upgrade
```

The test runs on the KubeVirt example of
[`examples/kubevirt`](https://github.com/chalkos-dev/chalkos-controller/tree/main/examples/kubevirt),
which the [KubeVirt guide](../guides/kubevirt.md) includes, so the guide, the example and the test
share one copy of each manifest. `nix run .#e2e` runs the example's `run.sh up` with
`CONTROLLER_IMAGE_ARCHIVE` set to the controller's image built from the tree and `SKIP_CLUSTER`
set: it creates the kind cluster, installs KubeVirt, CDI and cloud-provider-kind, loads the image,
installs the controller with `config/default` and the classes of `examples/kubevirt/classes`. Then
it runs `go test -tags e2e ./test/e2e`, which applies `examples/kubevirt/cluster`. It runs
`run.sh down` at the end unless `E2E_KEEP` is set. `run.sh`'s log, the kubeconfig and, after a
failed run, the kind logs, the objects, the controller's log and the VMs' serial consoles go to
`e2e-artifacts/`, or to the directory `E2E_ARTIFACTS` names. With the cluster kept,
`e2e-artifacts/kubeconfig` reaches it and `virtctl console -n prod <vm>` gives a VM's console.
`nix run .#kubevirt-example -- up` runs the example alone, with the controller's release. When
other VM tests share the machine, run one at a time, for example under `flock`.

`TestProvisionedCluster` has two paths. By default the cluster runs the chalkos-k8s release that
the example's `cluster/cluster.yaml` pins, and the test scales the workers, replaces one, rolls a
config change and deletes the cluster. With `E2E_UPGRADE=1` the cluster starts on the release
before, `startImage` in `test/e2e/e2e_test.go`, and the test upgrades it to the example's release
instead; that takes 10 to 20 minutes more. Renovate moves the example's release, and
`renovate-fixup.yml` sets the example's boot disk and the test's start release to match it with
`.github/scripts/e2e-images.sh`. The same script moves the [KubeVirt guide](../guides/kubevirt.md)
to that release: the chalkos-k8s release it names, and the chalkctl it installs, from the chalkos release that
chalkos-k8s pins at the release's tag.

CI runs the default path on a ready pull request with the label `e2e`, and the upgrade path with
the label `e2e:upgrade`; give a pull request both to run both side by side. Nightly on `main` and
by hand from the Actions tab, both paths run, and a failure there opens the issue labelled
`ci-failure` or comments on the open one. It is no required check.

## Run a local build in kind

`nix build .#image` builds the image as a Docker image archive, tagged with the version of
`version.nix`. `kind load image-archive` loads it into a kind cluster's nodes:

```sh
nix build .#image
kind load image-archive result
kubectl apply -k config/default
```

`config/default` names the image by the same tag, such as
`ghcr.io/chalkos-dev/chalkos-controller:v0.9.1`, so `kubectl apply -k config/default` runs the <!-- x-release-please-version -->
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
docker tag ghcr.io/chalkos-dev/chalkos-controller:v0.9.1 localhost/chalkos-controller:dev # x-release-please-version
kind load docker-image localhost/chalkos-controller:dev
kubectl apply -k dev
```

`nix build .#install` renders `install.yaml` as a release does: `result/install.yaml` names the
image by its tag and the digest of the local archive, and `result/digest` holds the digest.
`nix build .#chart` packages the chart the same way, as
`result/chalkos-controller-<version>.tgz`. The chart in `charts/chalkos-controller` names the
image by its tag alone, so `helm install chalkos-controller charts/chalkos-controller` runs a
loaded image as `kubectl apply -k config/default` does.
