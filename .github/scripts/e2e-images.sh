#!/usr/bin/env bash
# Sets the e2e's pins that follow from image, the chalkos-k8s release Renovate moves in
# test/e2e/e2e_test.go: bootDisk to that release's boot disk, and startImage and startDisk to the
# release before it, the image's highest release tag below image's, which the upgrade path starts
# the cluster on. Each by the digest a pull of its tag resolves.
#
# The KubeVirt guide runs the same release: the script sets the guide's image, its boot disks and
# the release it names to image's, and the chalkctl it installs to the chalkos release that
# chalkos-k8s pins at that tag.
set -euo pipefail
test=test/e2e/e2e_test.go
guide=docs/guides/kubevirt.md
repository=chalkos-dev/chalkos-k8s
ref=$(sed -nE "s#^\\s*image\\s+= \"ghcr\\.io/$repository/([a-z0-9-]+):(v[0-9]+\\.[0-9]+\\.[0-9]+)@sha256:[0-9a-f]{64}\"\$#\\1 \\2#p" "$test")
read -r image target <<<"$ref"
if [ -z "${target:-}" ]; then
  echo "e2e-images.sh: no image in $test" >&2
  exit 1
fi

# token NAME prints a pull token for the repository's image NAME.
token() {
  curl -fsS "https://ghcr.io/token?scope=repository:$repository/$1:pull" | jq -r .token
}

# digest NAME TAG prints the digest of the manifest NAME:TAG names, as a pull resolves it.
digest() {
  curl -fsSI -H "Authorization: Bearer $(token "$1")" \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
    "https://ghcr.io/v2/$repository/$1/manifests/$2" |
    tr -d '\r' | sed -nE 's/^docker-content-digest: (sha256:[0-9a-f]{64})$/\1/Ip'
}

tags=$(curl -fsS -H "Authorization: Bearer $(token "$image")" "https://ghcr.io/v2/$repository/$image/tags/list?n=10000" |
  jq -r '.tags[]' | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' || true)
start=$(printf '%s\n%s\n' "$tags" "$target" | sort -uV | grep -B1 -Fx "$target" | grep -vFx "$target" || true)
if [ -z "$start" ]; then
  echo "e2e-images.sh: $image has no release before $target" >&2
  exit 1
fi
disk_digest=$(digest "$image-disk" "$target")
start_digest=$(digest "$image" "$start")
start_disk_digest=$(digest "$image-disk" "$start")
if [ -z "$disk_digest" ] || [ -z "$start_digest" ] || [ -z "$start_disk_digest" ]; then
  echo "e2e-images.sh: no digest for $image-disk:$target, $image:$start or $image-disk:$start" >&2
  exit 1
fi

sed -i -E \
  -e "s#^(\\s*bootDisk\\s+= )\"[^\"]*\"#\\1\"ghcr.io/$repository/$image-disk@$disk_digest\"#" \
  -e "s#^(\\s*startImage\\s+= )\"[^\"]*\"#\\1\"ghcr.io/$repository/$image:$start@$start_digest\"#" \
  -e "s#^(\\s*startDisk\\s+= )\"[^\"]*\"#\\1\"ghcr.io/$repository/$image-disk@$start_disk_digest\"#" \
  "$test"
echo "image: $image:$target, $image-disk@$disk_digest; start: $image:$start@$start_digest, $image-disk@$start_disk_digest"

chalkctl=$(curl -fsS "https://raw.githubusercontent.com/$repository/$target/flake.nix" |
  sed -nE 's#^\s*inputs\.chalkos\.url = "github:chalkos-dev/chalkos/(v[0-9]+\.[0-9]+\.[0-9]+)";.*#\1#p')
if [ -z "$chalkctl" ]; then
  echo "e2e-images.sh: chalkos-k8s $target pins no chalkos release" >&2
  exit 1
fi
image_digest=$(sed -nE "s#^\s*image\s+= \"ghcr\.io/$repository/$image:$target@(sha256:[0-9a-f]{64})\"\$#\1#p" "$test")
sed -i -E \
  -e "s#(oci: \")ghcr\.io/$repository/$image:v[^@\"]+@sha256:[0-9a-f]{64}\"#\1ghcr.io/$repository/$image:$target@$image_digest\"#" \
  -e "s#(bootDisk: \"docker://)ghcr\.io/$repository/$image-disk@sha256:[0-9a-f]{64}\"#\1ghcr.io/$repository/$image-disk@$disk_digest\"#" \
  -e "s#chalkos-k8s v[0-9]+\.[0-9]+\.[0-9]+#chalkos-k8s $target#g" \
  -e "s#chalkos v[0-9]+\.[0-9]+\.[0-9]+#chalkos $chalkctl#g" \
  -e "s#github:chalkos-dev/chalkos/v[0-9]+\.[0-9]+\.[0-9]+\#chalkctl#github:chalkos-dev/chalkos/$chalkctl\#chalkctl#g" \
  -e "s#gh release download v[0-9]+\.[0-9]+\.[0-9]+ -R chalkos-dev/chalkos #gh release download $chalkctl -R chalkos-dev/chalkos #g" \
  "$guide"
echo "guide: $image:$target, chalkctl of chalkos $chalkctl"
