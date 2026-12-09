# The Helm chart as a release publishes it: charts/chalkos-controller with the image pinned by the
# digest of install.yaml, which crane digest --tarball computes from the image archive, packaged as
# chalkos-controller-<version>.tgz. Chart.yaml must name the version of version.nix already, as
# release-please sets both. digest holds the image's digest, for the release workflow.
{
  lib,
  runCommand,
  kubernetes-helm,
  image,
  install,
}:
let
  version = lib.removePrefix "v" image.tag;
in
runCommand "chalkos-controller-chart"
  {
    src = lib.fileset.toSource {
      root = ../../charts/chalkos-controller;
      fileset = ../../charts/chalkos-controller;
    };
    nativeBuildInputs = [ kubernetes-helm ];
  }
  ''
    export HOME=$TMPDIR
    cp -r --no-preserve=mode $src chalkos-controller
    for field in version appVersion; do
      grep -qE "^$field: \"?${version}\"? # x-release-please-version$" chalkos-controller/Chart.yaml || {
        echo "error: Chart.yaml's $field is not ${version}, the version of version.nix" >&2
        exit 1
      }
    done
    digest=$(cat ${install}/digest)
    sed -i "s|^  digest: \"\"$|  digest: $digest|" chalkos-controller/values.yaml
    grep -qxF "  digest: $digest" chalkos-controller/values.yaml || {
      echo "error: values.yaml has no empty image.digest to pin" >&2
      exit 1
    }
    helm lint --strict chalkos-controller
    mkdir $out
    helm package chalkos-controller --destination $out
    echo "$digest" >$out/digest
    helm template chalkos-controller $out/chalkos-controller-${version}.tgz | grep -qxF "          image: ${image.repository}:${image.tag}@$digest" || {
      echo "error: the chart does not run ${image.repository}:${image.tag}@$digest" >&2
      exit 1
    }
  ''
