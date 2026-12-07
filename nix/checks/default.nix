# The repository's checks: the Go tests and vet, the format of the Go and Nix code, and, once
# go.mod requires chalkos, that go.mod and flake.lock pin the same chalkos.
{
  pkgs,
  chalkos-controller,
  outPath,
}:
{
  go-test = chalkos-controller.overrideAttrs {
    pname = "chalkos-controller-go-test";
    buildPhase = ''
      runHook preBuild
      go vet ./...
      go test ./...
      runHook postBuild
    '';
    installPhase = "touch $out";
    doCheck = false;
  };

  lint =
    pkgs.runCommand "chalkos-controller-lint"
      {
        nativeBuildInputs = [
          pkgs.chalkos.go
          pkgs.nixfmt
          pkgs.deadnix
          pkgs.jq
        ];
      }
      ''
        cd ${outPath}
        unformatted=$(gofmt -l .)
        if [ -n "$unformatted" ]; then
          echo "error: gofmt would change these files:" >&2
          echo "$unformatted" >&2
          exit 1
        fi
        # A go.mod that requires chalkos requires the chalkos that flake.lock pins: the commit of
        # a pseudo-version, or the tag the flake's input names.
        if want=$(grep -oP 'github.com/chalkos-dev/chalkos \Kv\S+' go.mod); then
          rev=$(jq -r .nodes.chalkos.locked.rev flake.lock)
          ref=$(jq -r '.nodes.chalkos.original.ref // .nodes.chalkos.original.rev' flake.lock)
          case $want in
            *-*-*) [ "''${rev:0:12}" = "''${want##*-}" ] ;;
            *) [ "$ref" = "$want" ] ;;
          esac || {
            echo "error: go.mod requires chalkos $want, but flake.lock pins $rev ($ref); move both together" >&2
            exit 1
          }
        fi
        nix=$(find . -name '*.nix')
        nixfmt --check $nix
        deadnix --fail $nix
        touch $out
      '';
}
