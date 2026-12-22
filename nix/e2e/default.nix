# nix run .#e2e [-- <go test flags>]: the kind + KubeVirt end-to-end test. It needs Docker and
# /dev/kvm.
#
# examples/kubevirt/run.sh creates the kind cluster and installs the controller built from this
# tree. The tests in test/e2e then create the example's cluster in it.
#
# E2E_KEEP=1 keeps the kind cluster afterwards, E2E_UPGRADE=1 runs the upgrade path, and
# E2E_ARTIFACTS sets the directory for logs and the kubeconfig.
{
  pkgs,
  image,
  kubevirt-example,
}:
pkgs.writeShellApplication {
  name = "chalkos-controller-e2e";
  runtimeInputs = [
    pkgs.kind
    pkgs.kubectl
    pkgs.chalkos.go
    pkgs.coreutils
  ];
  text = ''
    if [ ! -f go.mod ] || [ ! -d test/e2e ]; then
      echo "chalkos-controller-e2e: run it in the repository's root" >&2
      exit 1
    fi
    export CLUSTER=''${E2E_CLUSTER:-chalkos-e2e} CONTROLLER_IMAGE_ARCHIVE=${image} SKIP_CLUSTER=1
    export WORKDIR=''${E2E_ARTIFACTS:-$PWD/e2e-artifacts}
    export KUBECONFIG=$WORKDIR/kubeconfig
    run=${pkgs.lib.getExe kubevirt-example}

    collect() {
      kind export logs "$WORKDIR/kind" --name "$CLUSTER" || true
      kubectl get nodes -o wide >"$WORKDIR/nodes.txt" || true
      kubectl get vmi -A -o wide >"$WORKDIR/vmis.txt" || true
      kubectl get -A -o yaml clusters.fleet.chalkos.dev,machinepools,machines,machineconfigs,operations \
        >"$WORKDIR/chalkos.yaml" || true
      kubectl get -A -o yaml provisionclasses,provisions,endpoints.fleet.chalkos.dev >"$WORKDIR/provisions.yaml" || true
      kubectl get -A -o yaml virtualmachines,virtualmachineinstances,datavolumes,services,pods >"$WORKDIR/infra.yaml" || true
      kubectl logs -n chalkos-system deploy/chalkos-controller >"$WORKDIR/controller.log" || true
      for pod in $(kubectl get pods -A -l kubevirt.io=virt-launcher -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{" "}{end}'); do
        kubectl logs -n "''${pod%/*}" "''${pod#*/}" -c guest-console-log >"$WORKDIR/console-''${pod#*/}.log" || true
      done
    }
    cleanup() {
      status=$?
      if [ "$status" -ne 0 ]; then collect; fi
      if [ -z "''${E2E_KEEP:-}" ]; then
        "$run" down || true
        rm -f "$KUBECONFIG"
      fi
      exit "$status"
    }
    trap cleanup EXIT

    mkdir -p "$WORKDIR"
    "$run" up
    go test -tags e2e -count 1 -timeout 150m -v ./test/e2e "$@"
  '';
}
