# Contributing to chalkos-controller

chalkos-controller takes changes as pull requests against `main`. It follows chalkos's conventions,
which [chalkos's contributing
guide](https://github.com/chalkos-dev/chalkos/blob/main/CONTRIBUTING.md) and its
[Contribute](https://chalkos.dev/contribute/) pages describe in more detail.

## Develop

The site's Contribute pages describe the work itself:

- [Develop](https://controller.chalkos.dev/contribute/develop/): the development shell, the
  tests, the end-to-end test and a local build in kind.
- [Change the API](https://controller.chalkos.dev/contribute/change-the-api/): where the Go types
  of the kinds live and how a change reaches the CRDs.
- [Releases](https://controller.chalkos.dev/contribute/releases/): how release-please cuts a
  release.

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

Every pull request that is not a draft also runs `nix run .#govulncheck`, which checks the Go code
against the Go vulnerability database and fails when the code calls a function with a known
vulnerability. Run it the same way before you push a dependency change. On the release pull
request, the job `release-pr` checks that the pull request holds one commit, release-please's, on
the tip of `main`. Do not press Update branch on it: release-please rebuilds it after each push to
`main`.

A push to `main` runs `nix flake check` and govulncheck, and the nightly run does the same each
night, since the vulnerability database changes without a push. A failure opens the issue labelled
`ci-failure`, or comments on the open one. The kind + KubeVirt end-to-end test runs on labels and
at night, as [Develop](docs/contribute/develop.md) describes.

## Licence

chalkos-controller is licensed under the [Apache License 2.0](LICENSE). A contribution is licensed under
the same terms.
