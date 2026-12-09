{
  description = "chalkos-controller: a Kubernetes controller that manages chalkos clusters";

  # chalkos pinned to a commit of its main branch, and its nixpkgs: the controller builds with
  # chalkos's Go toolchain, and its docs with chalkos's theme. go.mod requires the same commit, and
  # the two move together.
  inputs.chalkos.url = "github:chalkos-dev/chalkos/c5aeac15b0c34816aadff7f771981715e935993f";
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
      chalkos-controller = pkgs.callPackage ./nix/packages/chalkos-controller.nix { };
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

      # nix flake check: the Go tests, the lint and the strict docs build.
      checks.${system} = {
        inherit docs;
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
