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
      ../../api
      ../../cmd
      # The CRDs, which the envtest suite of the check go-test serves.
      ../../config
      (lib.fileset.maybeMissing ../../pkg)
    ];
  };
  # .github/scripts/vendor-hash.sh sets it to the hash of the modules go.mod requires.
  vendorHash = "sha256-F04UHHfyv4cC0wqJ73cp4VjUIJhnzV1VN+N5Afcgs80=";
  subPackages = [ "cmd/chalkos-controller" ];
  doCheck = false;
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-X main.version=${version}"
  ];
  meta.mainProgram = "chalkos-controller";
}
