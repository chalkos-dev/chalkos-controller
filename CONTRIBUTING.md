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

## Change the API

The Go types of the `fleet.chalkos.dev` kinds live in chalkos, in
[`pkg/fleet/v1alpha1`](https://github.com/chalkos-dev/chalkos/tree/main/pkg/fleet/v1alpha1), so
that chalkctl and the controller read the same objects. The controller generates its CRDs and the
API reference from the version of that package `go.mod` requires. An API change takes three steps:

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
summary in the imperative, such as `docs: describe the fleet model`. The body, when there is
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
