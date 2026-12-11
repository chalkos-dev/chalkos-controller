# The repository's checks: the Go tests and vet, with the envtest suites against the CRDs; that
# the KubeVirt example's classes and cluster build with kustomize; that the deepcopy code, the CRDs, the RBAC and the API
# reference match the API types and the RBAC markers; that the Helm chart passes helm lint and
# renders what config/default does; the format of the Go and Nix code; and that go.mod and
# flake.lock pin the same chalkos.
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

  # kubectl apply -k examples/kubevirt/classes and examples/kubevirt/cluster need kustomizations
  # that build. pkg/provision's tests compile and render the classes themselves.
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

  # helm template with the default values renders the objects of kustomize build config/default,
  # the namespace aside, which the chart creates only with namespace.create=true: the same kinds
  # and names, and the same objects once the labels Helm adds are dropped. With
  # namespace.create=true it renders the namespace too.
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
        # Each object as JSON with sorted keys, sorted by kind and name, without the labels Helm
        # adds. The chart puts app.kubernetes.io/name on every object, install.yaml on the
        # Deployment and its pods alone, so the objects' own labels are compared without it, and
        # the pods' with it.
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
