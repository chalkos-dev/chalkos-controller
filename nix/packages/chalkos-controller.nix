# chalkos-controller, built with the Go toolchain of the pinned chalkos, which names the Go release
# of chalkos's go.mod. Its Go tests run in the check go-test, which builds the same source.
{
  lib,
  buildGoModule,
  chalkos,
}:
(buildGoModule.override { inherit (chalkos) go; }) rec {
  pname = "chalkos-controller";
  version = import ../../version.nix;
  src = lib.fileset.toSource {
    root = ../..;
    fileset = lib.fileset.unions [
      ../../go.mod
      ../../go.sum
      ../../cmd
      # The CRDs, which the envtest suites of the check go-test serve.
      ../../config
      # The example classes, which the golden tests of pkg/provision render.
      ../../examples
      ../../pkg
      ../../test
    ];
  };
  # .github/scripts/vendor-hash.sh sets it to the hash of the modules go.mod requires. The modules
  # are a module download rather than vendor/, so the SBOM reads their licences from their source,
  # as chalkos's programs do.
  proxyVendor = true;
  vendorHash = "sha256-6LrBby+Rzk+gO5iZ0HY9BHDRVRZnWHyJNRu3iT5zWOk=";
  subPackages = [ "cmd/chalkos-controller" ];
  doCheck = false;
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-X main.version=${version}"
  ];
  meta = {
    mainProgram = "chalkos-controller";
    license = lib.licenses.asl20;
  };
}
