# The documentation site, built with chalkos.lib.docs.mkSite from zensical.toml and docs/ in the
# theme of the chalkos sites, from the chalkos this flake pins. The build is strict, so a broken
# link or a page the navigation leaves out fails it, and it fails first when the navigation names a
# page docs/ lacks. The flake's source holds tracked files alone.
{ pkgs, chalkos }:
chalkos.lib.docs.mkSite {
  inherit pkgs;
  name = "chalkos-controller-docs";
  src = pkgs.lib.fileset.toSource {
    root = ../../.;
    fileset = pkgs.lib.fileset.unions [
      ../../zensical.toml
      ../../docs
    ];
  };
}
