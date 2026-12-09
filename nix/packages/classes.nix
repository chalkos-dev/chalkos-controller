# classes.yaml, the release asset with the shipped ProvisionClasses and the ClusterRoles of what
# they make: kustomize build config/classes.
{
  lib,
  runCommand,
  kustomize,
}:
runCommand "chalkos-controller-classes"
  {
    src = lib.fileset.toSource {
      root = ../../config/classes;
      fileset = ../../config/classes;
    };
    nativeBuildInputs = [ kustomize ];
  }
  ''
    mkdir $out
    kustomize build $src >$out/classes.yaml
  ''
