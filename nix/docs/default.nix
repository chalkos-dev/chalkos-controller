# Builds the documentation site from docs/ and zensical.toml with chalkos's theme. Broken links,
# missing includes and pages missing from the navigation fail the build. Only files tracked by git
# are seen.
{ pkgs, chalkos }:
let
  inherit (pkgs) lib;
  # The files outside docs/ and examples/ that the pages include as snippets, by directory.
  snippets = {
    "cmd/chalkos-controller" = [ "main.go" ];
    "config/policy" = [ "operations.yaml" ];
    "nix/packages" = [ "generate.nix" ];
    "pkg/controllers" = [
      "bootstrap.go"
      "env.go"
      "images.go"
      "images_test.go"
      "install_test.go"
      "machine.go"
      "provision.go"
      "release.go"
      "secrets.go"
    ];
    "pkg/node" = [ "install.go" ];
    "pkg/ops" = [
      "decide.go"
      "execute.go"
      "ops.go"
    ];
    "pkg/provision" = [
      "instance.go"
      "members_test.go"
      "remove.go"
      "rules_test.go"
    ];
    "pkg/runs" = [
      "decide.go"
      "execute_test.go"
    ];
    "test/crd" = [ "crd_test.go" ];
  };
in
chalkos.lib.docs.mkSite {
  inherit pkgs;
  name = "chalkos-controller-docs";
  src = lib.fileset.toSource {
    root = ../../.;
    fileset = lib.fileset.unions (
      [
        ../../zensical.toml
        ../../docs
        # The KubeVirt guide includes files from here.
        ../../examples
      ]
      ++ lib.concatLists (lib.mapAttrsToList (dir: map (path: ../../. + "/${dir}/${path}")) snippets)
    );
  };
}
