# install.yaml, the release asset that installs the controller: kustomize build config/default with
# the image named by its tag and its digest, which crane digest --tarball computes from the image
# archive. config/manager must name the image by exactly that tag already. digest holds the digest
# alone, for the release workflow, which checks that crane push gives the image the same digest.
{
  lib,
  runCommand,
  crane,
  kustomize,
  image,
}:
runCommand "chalkos-controller-install"
  {
    src = lib.fileset.toSource {
      root = ../../config;
      fileset = ../../config;
    };
    nativeBuildInputs = [
      crane
      kustomize
    ];
  }
  ''
    cp -r --no-preserve=mode $src config
    # config/manager names the image by the tag of version.nix, which release-please sets in both.
    kustomize build config/default >unpinned.yaml
    sed -nE 's/^ *(- )?image: //p' unpinned.yaml | grep -qxF "${image.repository}:${image.tag}" || {
      echo "error: config/manager does not name the image ${image.repository}:${image.tag}" >&2
      exit 1
    }
    digest=$(crane digest --tarball ${image})
    mkdir $out
    echo "$digest" >$out/digest
    (cd config/default && kustomize edit set image "${image.repository}=${image.repository}:${image.tag}@$digest")
    kustomize build config/default >$out/install.yaml
    sed -nE 's/^ *(- )?image: //p' $out/install.yaml | grep -qxF "${image.repository}:${image.tag}@$digest" || {
      echo "error: install.yaml does not name ${image.repository}:${image.tag}@$digest" >&2
      exit 1
    }
  ''
