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
      ../../pkg
      ../../test
    ];
  };
  # .github/scripts/vendor-hash.sh sets it to the hash of the modules go.mod requires.
  vendorHash = "sha256-Za48oSAAfB6V241xIrkkWbkNtEM4R4VLcPcl+f34CR4=";
  subPackages = [ "cmd/chalkos-controller" ];
  doCheck = false;
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-X main.version=${version}"
  ];
  meta.mainProgram = "chalkos-controller";
}
