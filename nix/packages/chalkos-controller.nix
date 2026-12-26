# The controller, built with chalkos's Go toolchain. The check go-test runs its tests.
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
      # The envtest suites install these CRDs.
      ../../config
      # The golden tests of pkg/provision render these classes.
      ../../examples
      ../../pkg
      ../../test
    ];
  };
  # Set by .github/scripts/vendor-hash.sh. proxyVendor keeps the modules' full source, from which
  # the SBOM reads their licences.
  proxyVendor = true;
  vendorHash = "sha256-IVn5OCVTboZ4kNYNfQ0v5Pl4evLQyd9eq7LZpo1FKG8=";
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
