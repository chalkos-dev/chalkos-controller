{
  description = "chalkos-controller: a Kubernetes controller that manages chalkos clusters";

  # The controller uses chalkos's nixpkgs, Go toolchain and docs theme. Keep this version equal to
  # the one in go.mod.
  inputs.chalkos.url = "github:chalkos-dev/chalkos/v0.40.0";
  inputs.nixpkgs.follows = "chalkos/nixpkgs";

  outputs =
    {
      self,
      chalkos,
      nixpkgs,
    }:
    let
      system = "x86_64-linux";
      pkgs = nixpkgs.legacyPackages.${system}.extend chalkos.overlays.default;
      # chalkos's nix/sbom.nix builds the SBOM of the binary.
      chalkos-controller = (pkgs.callPackage ./nix/packages/chalkos-controller.nix { }).overrideAttrs (
        final: old: {
          passthru = old.passthru // {
            sbom = sbom.program final.finalPackage;
          };
        }
      );
      sbom = import "${chalkos}/nix/sbom.nix" {
        inherit pkgs;
        # bombon is only needed for the SBOMs of images.
        bombon = null;
      };
      # The container image and install.yaml, the release's manifests with the image pinned.
      image = pkgs.callPackage ./nix/packages/image.nix { inherit chalkos-controller; };
      install = pkgs.callPackage ./nix/packages/install.nix { inherit image; };
      # The Helm chart, packaged with the image pinned by the same digest.
      chart = pkgs.callPackage ./nix/packages/chart.nix { inherit image install; };
      # kube-apiserver and etcd for the envtest suite.
      envtest-assets = import ./nix/packages/envtest-assets.nix { inherit pkgs; };
      # Writes the API reference of the docs from the API types.
      crd-ref-docs = pkgs.callPackage ./nix/packages/crd-ref-docs.nix { };
      # Regenerates the CRDs, the RBAC and the API reference from chalkos's API types and the
      # RBAC markers.
      generate = import ./nix/packages/generate.nix { inherit pkgs crd-ref-docs; };
      # The documentation site, published at controller.chalkos.dev.
      docs = import ./nix/docs { inherit pkgs chalkos; };
      # nix run .#kubevirt-example -- up | down: the KubeVirt example on a kind cluster.
      kubevirt-example = pkgs.callPackage ./nix/packages/kubevirt-example.nix { };
      # nix run .#e2e: the kind + KubeVirt end-to-end test, on the KubeVirt example.
      e2e = import ./nix/e2e { inherit pkgs image kubevirt-example; };
    in
    {
      packages.${system} = {
        inherit
          chalkos-controller
          chart
          crd-ref-docs
          docs
          e2e
          envtest-assets
          generate
          image
          install
          kubevirt-example
          ;
        default = chalkos-controller;
      };

      apps.${system} = {
        # nix run .#generate: write the CRDs, the RBAC and the API reference after a chalkos bump
        # or a change to an RBAC marker.
        generate = {
          type = "app";
          program = pkgs.lib.getExe generate;
          meta.description = "Regenerate the CRDs, the RBAC and the API reference";
        };
        # chalkos's govulncheck, run on the Go code of the working directory.
        govulncheck = chalkos.apps.${system}.govulncheck;
        # nix run .#kubevirt-example -- up | down: examples/kubevirt/run.sh.
        kubevirt-example = {
          type = "app";
          program = pkgs.lib.getExe kubevirt-example;
          meta.description = "Run the KubeVirt example on a kind cluster";
        };
        # nix run .#e2e [-- <go test flags>]: the kind + KubeVirt end-to-end test.
        e2e = {
          type = "app";
          program = pkgs.lib.getExe e2e;
          meta.description = "Run the kind + KubeVirt end-to-end test";
        };
      };

      # What nix flake check runs.
      checks.${system} = {
        inherit
          chart
          docs
          e2e
          image
          install
          kubevirt-example
          ;
        sbom =
          pkgs.runCommand "chalkos-controller-sbom"
            {
              nativeBuildInputs = sbom.validateInputs;
              file = chalkos-controller.sbom;
            }
            ''
              ${sbom.validate}
              validate-cyclonedx "$file"
              touch $out
            '';
      }
      // import ./nix/checks {
        inherit
          pkgs
          chalkos-controller
          envtest-assets
          generate
          ;
        inherit (self) outPath;
      };

      devShells.${system}.default = pkgs.mkShell {
        packages = [
          pkgs.chalkos.go
          pkgs.chalkos.go.tools.gopls.latest
          pkgs.kubernetes-controller-tools
          pkgs.kustomize
          pkgs.kubernetes-helm
          pkgs.crane
          # The e2e's tools, and virtctl for a VM's console.
          pkgs.kind
          pkgs.kubectl
          pkgs.cloud-provider-kind
          pkgs.kubevirt
          pkgs.nixfmt
          pkgs.deadnix
          generate
        ];
        # The envtest suite runs kube-apiserver and etcd from this directory.
        KUBEBUILDER_ASSETS = envtest-assets;
      };

      formatter.${system} = pkgs.nixfmt-tree;
    };
}
