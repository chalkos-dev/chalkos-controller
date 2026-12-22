#!/usr/bin/env bash
# Moves the dependency DEP, a chalkos-dev repository such as chalkos, to REF. REF is a release tag,
# or a commit if the change in DEP is not released yet:
#
#   bump-upstream.sh DEP REF
#
# DEP's flake input is updated first, so that the development shell has the Go version DEP builds
# with. go get and go mod tidy then update go.mod.
#
# A new release of DEP may require a newer version of another chalkos-dev module. The flake inputs
# of those modules are therefore set to the versions in go.mod.
#
# Finally, vendor-hash.sh updates the vendor hash, and nix run .#generate, if the flake has it,
# updates the files generated from the dependencies' Go packages.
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
