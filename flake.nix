{
  description = "chalkos-controller: a Kubernetes controller that manages chalkos clusters";

  # chalkos pinned to a commit of its main branch, and its nixpkgs: the controller builds with
  # chalkos's Go toolchain, and its docs with chalkos's theme. go.mod requires the same commit, and
  # the two move together.
  inputs.chalkos.url = "github:chalkos-dev/chalkos/v0.26.1";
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
      # The controller, whose sbom is the CycloneDX SBOM of its binary, built by chalkos's
      # nix/sbom.nix as chalkos builds chalkctl's.
      chalkos-controller = (pkgs.callPackage ./nix/packages/chalkos-controller.nix { }).overrideAttrs (
        final: old: {
          passthru = old.passthru // {
            sbom = sbom.program final.finalPackage;
          };
        }
      );
      sbom = import "${chalkos}/nix/sbom.nix" {
        inherit pkgs;
        # Only the SBOMs of images need bombon.
        bombon = null;
      };
      # The container image and install.yaml, the release's manifests with the image pinned.
      image = pkgs.callPackage ./nix/packages/image.nix { inherit chalkos-controller; };
      install = pkgs.callPackage ./nix/packages/install.nix { inherit image; };
      # kube-apiserver and etcd for the envtest suite.
      envtest-assets = import ./nix/packages/envtest-assets.nix { inherit pkgs; };
      # Writes the API reference of the docs from the API types.
      crd-ref-docs = pkgs.callPackage ./nix/packages/crd-ref-docs.nix { };
      # Regenerates the CRDs, the RBAC and the API reference from chalkos's API types and the
      # RBAC markers.
      generate = import ./nix/packages/generate.nix { inherit pkgs crd-ref-docs; };
      # The documentation site, published at controller.chalkos.dev.
      docs = import ./nix/docs { inherit pkgs chalkos; };
    in
    {
      packages.${system} = {
        inherit
          chalkos-controller
          crd-ref-docs
          docs
          envtest-assets
          generate
          image
          install
          ;
        default = chalkos-controller;
      };

      # nix run .#generate: write the CRDs, the RBAC and the API reference after a chalkos bump or
      # a change to an RBAC marker.
      apps.${system}.generate = {
        type = "app";
        program = pkgs.lib.getExe generate;
        meta.description = "Regenerate the CRDs, the RBAC and the API reference";
      };

      # nix flake check: the Go tests, the lint, the strict docs build, the image, install.yaml and
      # the SBOM.
      checks.${system} = {
        inherit docs image install;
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
          pkgs.crane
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
