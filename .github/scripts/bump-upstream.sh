#!/usr/bin/env bash
# Moves the dependency DEP, a repository of chalkos-dev such as chalkos, to REF, a release's tag
# or, for a change of DEP that has no release yet, a commit:
#
#   bump-upstream.sh DEP REF
#
# The flake input of DEP takes REF first, so that the Go of the development shell is the one DEP
# builds with. go get then sets go.mod's requirement of DEP and go mod tidy what follows from it.
# Each other flake input of a chalkos-dev repository takes the version go.mod now requires of its
# Go module, so the two move together: a release of DEP that requires a newer chalkos moves
# chalkos's input too. vendor-hash.sh sets the vendor hash, and nix run .#generate, where the
# flake has it, writes again what derives from the dependencies' Go packages.
set -euo pipefail

dep=$1 ref=$2
system=x86_64-linux

# pin INPUT REF sets the flake input INPUT to REF and locks it.
pin() {
  sed -i -E "s#(inputs\\.$1\\.url = \"github:chalkos-dev/$1/)[^\"]*\"#\\1$2\"#" flake.nix
  grep -q "inputs\\.$1\\.url = \"github:chalkos-dev/$1/$2\"" flake.nix || {
    echo "error: flake.nix has no input $1 of github:chalkos-dev/$1" >&2
    exit 1
  }
  nix flake update "$1"
}

pin "$dep" "$ref"
nix develop --command go get "github.com/chalkos-dev/$dep@$ref"
nix develop --command go mod tidy

sed -nE 's#^ *inputs\.([a-z0-9-]+)\.url = "github:chalkos-dev/\1/([^"]*)";.*#\1 \2#p' flake.nix |
  while read -r input pinned; do
    [ "$input" != "$dep" ] || continue
    required=$(nix develop --command go list -m -f '{{.Version}}' "github.com/chalkos-dev/$input" 2>/dev/null) || continue
    if [ "$required" != "$pinned" ]; then
      echo "$input: $pinned -> $required, as go.mod requires"
      pin "$input" "$required"
    fi
  done

.github/scripts/vendor-hash.sh
if nix eval --raw ".#apps.$system.generate.type" >/dev/null 2>&1; then
  nix run .#generate
fi
