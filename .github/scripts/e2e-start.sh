#!/usr/bin/env bash
# Starts the e2e's cluster on the chalkos-k8s release before the one it upgrades to: reads
# upgradeImage, the reference Renovate moves, from test/e2e/e2e_test.go, takes the image's
# highest release tag below it from the registry, and sets test/e2e/testdata/cluster.yaml's image
# and boot disk to that release's digests. The start is one release behind the target, never the
# same.
set -euo pipefail
test=test/e2e/e2e_test.go
cluster=test/e2e/testdata/cluster.yaml
repository=chalkos-dev/chalkos-k8s
ref=$(sed -nE "s#^const upgradeImage = \"ghcr\\.io/$repository/([a-z0-9-]+):(v[0-9]+\\.[0-9]+\\.[0-9]+)@sha256:[0-9a-f]{64}\"\$#\\1 \\2#p" "$test")
read -r image target <<<"$ref"
if [ -z "${target:-}" ]; then
  echo "e2e-start.sh: no upgradeImage in $test" >&2
  exit 1
fi

# digest NAME TAG prints the digest of the manifest NAME:TAG names, as a pull resolves it.
digest() {
  local token
  token=$(curl -fsS "https://ghcr.io/token?scope=repository:$repository/$1:pull" | jq -r .token)
  curl -fsSI -H "Authorization: Bearer $token" \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
    "https://ghcr.io/v2/$repository/$1/manifests/$2" |
    tr -d '\r' | sed -nE 's/^docker-content-digest: (sha256:[0-9a-f]{64})$/\1/Ip'
}

token=$(curl -fsS "https://ghcr.io/token?scope=repository:$repository/$image:pull" | jq -r .token)
tags=$(curl -fsS -H "Authorization: Bearer $token" "https://ghcr.io/v2/$repository/$image/tags/list?n=10000" |
  jq -r '.tags[]' | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' || true)
start=$(printf '%s\n%s\n' "$tags" "$target" | sort -uV | grep -B1 -Fx "$target" | grep -vFx "$target" || true)
if [ -z "$start" ]; then
  echo "e2e-start.sh: $image has no release before $target" >&2
  exit 1
fi
image_digest=$(digest "$image" "$start")
disk_digest=$(digest "$image-disk" "$start")
if [ -z "$image_digest" ] || [ -z "$disk_digest" ]; then
  echo "e2e-start.sh: no digest for $image:$start or $image-disk:$start" >&2
  exit 1
fi

sed -i -E \
  -e "s#ghcr\\.io/$repository/[a-z0-9-]+-kvm:v[0-9.]+@sha256:[0-9a-f]{64}#ghcr.io/$repository/$image:$start@$image_digest#g" \
  -e "s#ghcr\\.io/$repository/[a-z0-9-]+-kvm-disk@sha256:[0-9a-f]{64}#ghcr.io/$repository/$image-disk@$disk_digest#g" \
  -e "s#^\\# v[0-9.]+, the release before upgradeImage#\\# $start, the release before upgradeImage#" \
  "$cluster"
echo "start: $image:$start@$image_digest, $image-disk@$disk_digest; target: $target"
