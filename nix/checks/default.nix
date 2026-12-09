# The repository's checks: the Go tests and vet, with the envtest suites against the CRDs; that
# the example classes build with kustomize; that the deepcopy code, the CRDs, the RBAC and the API
# reference match the API types and the RBAC markers; the format of the Go and Nix code; and that
# go.mod and flake.lock pin the same chalkos.
{
  pkgs,
  chalkos-controller,
  envtest-assets,
  generate,
  outPath,
}:
{
  go-test = chalkos-controller.overrideAttrs {
    pname = "chalkos-controller-go-test";
    env.KUBEBUILDER_ASSETS = envtest-assets;
    buildPhase = ''
      runHook preBuild
      go vet ./...
      go test ./...
      runHook postBuild
    '';
    installPhase = "touch $out";
    doCheck = false;
  };

  # Runs nix run .#generate on the source and compares the result with the tracked files. The
  # package's source lacks docs/, so the API reference is compared with its tracked file alone.
  generated = chalkos-controller.overrideAttrs {
    pname = "chalkos-controller-generated";
    nativeBuildInputs = chalkos-controller.nativeBuildInputs ++ [ generate ];
    buildPhase = ''
      runHook preBuild
      chalkos-controller-generate
      if ! diff -ru "$src/config/crd" config/crd || ! diff -ru "$src/config/rbac" config/rbac ||
        ! diff -u "$src/pkg/api/v1alpha1/zz_generated.deepcopy.go" pkg/api/v1alpha1/zz_generated.deepcopy.go ||
        ! diff -u ${../../docs/reference/api.md} docs/reference/api.md; then
        echo "error: the generated files are stale; run nix run .#generate and commit the result" >&2
        exit 1
      fi
      runHook postBuild
    '';
    installPhase = "touch $out";
    doCheck = false;
  };

  # kubectl apply -k examples/classes needs a kustomization that builds. pkg/provision's tests
  # compile and render the classes themselves.
  example-classes =
    pkgs.runCommand "chalkos-controller-example-classes" { nativeBuildInputs = [ pkgs.kustomize ]; }
      ''
        kustomize build ${../../examples/classes} >/dev/null
        touch $out
      '';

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
