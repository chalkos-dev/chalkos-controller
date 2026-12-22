# Builds the documentation site from docs/ and zensical.toml with chalkos's theme. Broken links,
# missing includes and pages missing from the navigation fail the build. Only files tracked by git
# are seen.
{ pkgs, chalkos }:
chalkos.lib.docs.mkSite {
  inherit pkgs;
  name = "chalkos-controller-docs";
  src = pkgs.lib.fileset.toSource {
    root = ../../.;
    fileset = pkgs.lib.fileset.unions [
      ../../zensical.toml
      ../../docs
      # The KubeVirt guide includes files from here.
      ../../examples
    ];
  };
}
