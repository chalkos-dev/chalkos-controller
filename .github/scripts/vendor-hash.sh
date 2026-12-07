#!/usr/bin/env bash
# Sets the vendorHash of nix/packages/chalkos-controller.nix to the hash of the Go modules go.mod
# and go.sum now require: it builds the package with an empty hash and takes the hash Nix reports.
set -euo pipefail
file=nix/packages/chalkos-controller.nix
sed -i -E 's#vendorHash = (null|"sha256-[^"]*");#vendorHash = "sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=";#' "$file"
log=$(nix build --no-link .#chalkos-controller 2>&1 || true)
hash=$(sed -nE 's/^[[:space:]]*got:[[:space:]]*(sha256-[A-Za-z0-9+\/=]+)$/\1/p' <<<"$log" | head -n 1)
if [ -z "$hash" ]; then
  git checkout -- "$file"
  echo "the build reported no vendor hash:" >&2
  echo "$log" >&2
  exit 1
fi
sed -i -E "s#vendorHash = \"sha256-[^\"]*\";#vendorHash = \"$hash\";#" "$file"
echo "vendorHash = $hash"
