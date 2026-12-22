# The checks of nix flake check. Each one is described where it is defined.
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

  # Fails when nix run .#generate would change a tracked file.
  generated = chalkos-controller.overrideAttrs {
    pname = "chalkos-controller-generated";
    nativeBuildInputs = chalkos-controller.nativeBuildInputs ++ [ generate ];
    buildPhase = ''
      runHook preBuild
      chalkos-controller-generate
      if ! diff -ru "$src/config/crd" config/crd || ! diff -ru "$src/config/rbac" config/rbac ||
        ! diff -ru ${../../charts/chalkos-controller/crds} charts/chalkos-controller/crds ||
        ! diff -u ${../../charts/chalkos-controller/files/role.yaml} charts/chalkos-controller/files/role.yaml ||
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

  # The example's kustomizations must build. The tests of pkg/provision cover the classes
  # themselves.
  example-classes =
    pkgs.runCommand "chalkos-controller-example-classes" { nativeBuildInputs = [ pkgs.kustomize ]; }
      ''
        kustomize build ${../../examples/kubevirt/classes} >/dev/null
        touch $out
      '';
  example-kubevirt-cluster =
    pkgs.runCommand "chalkos-controller-example-kubevirt-cluster"
      { nativeBuildInputs = [ pkgs.kustomize ]; }
      ''
        kustomize build ${../../examples/kubevirt/cluster} >/dev/null
        touch $out
      '';

  # The chart with default values must render the same objects as config/default, apart from the
  # labels Helm adds. The namespace appears only with namespace.create=true.
  chart-config =
    pkgs.runCommand "chalkos-controller-chart-config"
      {
        nativeBuildInputs = [
          pkgs.kubernetes-helm
          pkgs.kustomize
          pkgs.yq-go
          pkgs.jq
        ];
        chart = ../../charts/chalkos-controller;
        config = ../../config;
      }
      ''
        export HOME=$TMPDIR
        helm lint --strict $chart
        # Prints each object as sorted JSON without Helm's labels. The chart sets
        # app.kubernetes.io/name on every object but install.yaml only on the Deployment and its
        # pods, so that label is compared for the pods only.
        normalise() {
          yq eval-all -o=json -I=0 'select(. != null)' | jq -S -s '
            def strip($keys): with_entries(select(.key | IN($keys[]) | not)) | select(. != {});
            ["app.kubernetes.io/instance", "app.kubernetes.io/version",
              "app.kubernetes.io/managed-by", "helm.sh/chart"] as $helm
            | map(
              (.metadata.labels |= (. // {} | strip($helm + ["app.kubernetes.io/name"])))
              | (if .spec.template.metadata.labels then .spec.template.metadata.labels |= strip($helm) else . end))
            | sort_by(.kind, .metadata.name)'
        }
        compare() {
          if ! diff -u <(jq -r '.[] | "\(.kind)/\(.metadata.name)"' $1) <(jq -r '.[] | "\(.kind)/\(.metadata.name)"' $2) ||
            ! diff -u $1 $2; then
            echo "error: $3; change charts/chalkos-controller with config/" >&2
            exit 1
          fi
        }
        kustomize build $config/default | normalise >kustomize.json
        jq 'map(select(.kind != "Namespace"))' kustomize.json >kustomize-no-namespace.json
        helm template chalkos-controller $chart --namespace chalkos-system --include-crds | normalise >helm.json
        compare kustomize-no-namespace.json helm.json "helm template renders other objects than kustomize build config/default"
        helm template chalkos-controller $chart --namespace chalkos-system --include-crds --set namespace.create=true |
          normalise >helm-namespace.json
        compare kustomize.json helm-namespace.json "helm template --set namespace.create=true renders other objects than kustomize build config/default"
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
        # go.mod and flake.lock must pin the same chalkos: the same commit or the same tag.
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
