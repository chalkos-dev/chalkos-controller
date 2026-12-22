# install.yaml: config/default with the image pinned by tag and digest. The digest comes from the
# image archive. The release workflow reads the attribute digest and checks that the pushed image
# has it too.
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
    # release-please keeps this tag equal to version.nix.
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
