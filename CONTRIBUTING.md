# Contributing to chalkos-controller

chalkos-controller takes changes as pull requests against `main`. It follows chalkos's conventions,
which [chalkos's contributing
guide](https://github.com/chalkos-dev/chalkos/blob/main/CONTRIBUTING.md) and its
[Contribute](https://chalkos.dev/contribute/) pages describe in more detail.

## Set up

You need an x86-64 Linux machine with Nix and flakes enabled. The development shell has every
other tool:

```sh
git clone https://github.com/chalkos-dev/chalkos-controller
cd chalkos-controller
nix develop
```

## Run the tests

```sh
nix develop -c go test ./...  # the Go tests, with the envtest suite
nix flake check               # the Go tests, the lint, the generated files and the strict docs build
```

The envtest suite needs `KUBEBUILDER_ASSETS`, which the development shell sets. After a change to
an RBAC marker, run `nix run .#generate` and commit the RBAC it writes.

## Run the end-to-end test

The end-to-end test runs the controller in a kind cluster with KubeVirt and CDI, and lets it
provision a chalkos Kubernetes cluster of KubeVirt VMs through the example ProvisionClasses. It
needs Docker, `/dev/kvm`, about 10 GiB of free memory and 20 GB of free disk, and takes about
25 minutes:

```sh
nix run .#e2e                                # every test
nix run .#e2e -- -run TestProvisionedCluster # one test; the arguments go to go test
E2E_KEEP=1 nix run .#e2e                     # keep the kind cluster chalkos-e2e afterwards
```

`nix run .#e2e` creates the kind cluster, installs KubeVirt, CDI and cloud-provider-kind, loads the
controller's image built from the tree, installs the controller with `config/default` and the
classes with `examples/classes`, and runs `go test -tags e2e ./test/e2e`. It deletes the cluster
at the end unless `E2E_KEEP` is set. A failed run writes the kind logs, the objects, the
controller's log and the VMs' serial consoles to `e2e-artifacts/`, or to the directory
`E2E_ARTIFACTS` names. With the cluster kept, `kind get kubeconfig --name chalkos-e2e` gives its
kubeconfig and `virtctl console -n e2e <vm>` a VM's console. When other VM tests share the
machine, run one at a time, for example under `flock`.

CI runs the test on a ready pull request with the label `e2e`, nightly on `main`, and by hand from
the Actions tab. It is no required check.

## Change the API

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

## Commit

Format the code with `gofmt -l -w .` and `nix fmt` before you commit. Commits follow
[Conventional Commits](https://www.conventionalcommits.org/): a type, an optional scope and a
summary in the imperative, such as `docs: describe the cluster model`. The body, when there is
one, says what changed and why.

Sign off every commit with `git commit -s`. The sign-off adds the trailer
`Signed-off-by: Your Name <you@example.com>`, which must match the commit's author. With it you
certify the [Developer Certificate of Origin](https://developercertificate.org/): you wrote the
change, or have the right to submit it under the project's licence, and you agree that it and
your sign-off are kept in the project's public record. The sign-off is the only trailer a commit
carries, so leave out `Co-Authored-By` and the like. To sign off the commits of a branch after
the fact, run `git rebase --signoff origin/main` and force-push.

Sign every commit too, with a GPG or SSH key that your GitHub account lists as a signing key:
`main` takes a pull request only when GitHub shows each of its commits as verified. For an SSH
key:

```sh
git config --global gpg.format ssh
git config --global user.signingkey ~/.ssh/id_ed25519.pub
git config --global commit.gpgsign true
```

You may write a change with the help of an AI tool. The person who signs it off answers for it:
they have read and understood it, and they certify its origin like that of any other change.

A change carries its tests and the documentation it affects.

## Open a pull request

Every change reaches `main` through a pull request, which a squash merge puts on `main` as one
commit, with the template's checklist filled in. The pull request's title becomes that commit's
subject, and release-please writes the changelog from it, so the title is a Conventional Commit
too. CI checks the title and every commit's sign-off and runs `nix flake check` on every pull
request.

## Licence

chalkos-controller is licensed under the [Apache License 2.0](LICENSE). A contribution is licensed under
the same terms.
