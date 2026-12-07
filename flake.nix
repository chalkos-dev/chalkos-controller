{
  description = "chalkos-controller: a Kubernetes controller that manages chalkos fleets";

  # chalkos pinned to a commit of its main branch, and its nixpkgs: the controller builds with
  # chalkos's Go toolchain, and its docs with chalkos's theme. Once go.mod requires chalkos, it
  # requires the same commit, and the two move together.
  inputs.chalkos.url = "github:chalkos-dev/chalkos/e5180a60be6c90c65d1c5380e37556abe0962a57";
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
      # The documentation site, published at controller.chalkos.dev.
      docs = import ./nix/docs { inherit pkgs chalkos; };
    in
    {
      packages.${system} = {
        inherit chalkos-controller docs;
        default = chalkos-controller;
      };

      # nix flake check: the Go tests, the lint and the strict docs build.
      checks.${system} = {
        inherit docs;
      }
      // import ./nix/checks {
        inherit pkgs chalkos-controller;
        inherit (self) outPath;
      };

      devShells.${system}.default = pkgs.mkShell {
        packages = [
          pkgs.chalkos.go
          pkgs.chalkos.go.tools.gopls.latest
          pkgs.nixfmt
          pkgs.deadnix
        ];
      };

      formatter.${system} = pkgs.nixfmt-tree;
    };
}
