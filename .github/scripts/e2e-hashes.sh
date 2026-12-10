#!/usr/bin/env bash
# Sets the hash of each fetchurl in nix/e2e/default.nix to the hash of the file its url names, so
# that a release Renovate moves the url to is fetched with a matching hash.
set -euo pipefail
file=nix/e2e/default.nix
urls=$(sed -nE 's/^[[:space:]]*url = "([^"]+)";$/\1/p' "$file")
while read -r url; do
  hash=$(nix store prefetch-file --json "$url" | jq -r .hash)
  # The hash is the line after the url.
  sed -i -E "\\#url = \"$url\";#{n;s#hash = \"[^\"]*\";#hash = \"$hash\";#}" "$file"
  echo "$url: $hash"
done <<<"$urls"
