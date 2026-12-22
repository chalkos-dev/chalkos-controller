# nix run .#kubevirt-example -- up | down: examples/kubevirt/run.sh with kind, kubectl and
# cloud-provider-kind from nixpkgs. config/ is included because run.sh installs from it when
# CONTROLLER_IMAGE_ARCHIVE is set.
{
  lib,
  writeShellApplication,
  kind,
  kubectl,
  cloud-provider-kind,
  docker-client,
  coreutils,
  findutils,
}:
let
  src = lib.fileset.toSource {
    root = ../..;
    fileset = lib.fileset.unions [
      ../../examples/kubevirt
      ../../config
    ];
  };
in
writeShellApplication {
  name = "chalkos-kubevirt-example";
  runtimeInputs = [
    kind
    kubectl
    cloud-provider-kind
    docker-client
    coreutils
    findutils
  ];
  text = ''
    KUBEVIRT_EXAMPLE_DIR=${src}/examples/kubevirt
  ''
  + builtins.readFile ../../examples/kubevirt/run.sh;
}
