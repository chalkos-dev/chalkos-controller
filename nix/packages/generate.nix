# chalkos-controller-generate writes the code and manifests controller-gen makes from the API
# types in api/ and the RBAC markers of the Go code: the deepcopy methods
# (api/*/zz_generated.deepcopy.go), the CRDs (config/crd/) and the controller's ClusterRole
# (config/rbac/).
# nix run .#generate runs it in the repository's root, and the check generated runs it on the
# source and fails when the tracked files differ.
{ pkgs }:
pkgs.writeShellApplication {
  name = "chalkos-controller-generate";
  runtimeInputs = [
    pkgs.chalkos.go
    pkgs.kubernetes-controller-tools
  ];
  text = ''
    if [ ! -f go.mod ] || [ ! -d api ]; then
      echo "chalkos-controller-generate: run it in the repository's root" >&2
      exit 1
    fi
    controller-gen object paths=./api/...
    rm -rf config/crd
    controller-gen crd paths=./api/... output:crd:artifacts:config=config/crd
    rm -rf config/rbac
    controller-gen rbac:roleName=chalkos-controller paths=./... output:rbac:artifacts:config=config/rbac
  '';
}
