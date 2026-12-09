# nix run .#e2e [-- <go test flags>]: the kind + KubeVirt end-to-end test. It creates a kind
# cluster whose node sees /dev/kvm, installs KubeVirt, CDI and cloud-provider-kind, loads the
# controller's image built from this tree, installs the controller and the example
# ProvisionClasses, and runs go test -tags e2e ./test/e2e with the kind cluster's kubeconfig. It
# runs outside Nix's sandbox and needs Docker and /dev/kvm. E2E_KEEP=1 keeps the cluster;
# E2E_ARTIFACTS names where the logs of a failed run go.
{
  pkgs,
  image,
}:
let
  kubevirtVersion = "v1.10.0";
  cdiVersion = "v1.67.0";
  kubevirtOperator = pkgs.fetchurl {
    url = "https://github.com/kubevirt/kubevirt/releases/download/${kubevirtVersion}/kubevirt-operator.yaml";
    hash = "sha256-rTbr+KqyBsU44XRumsKVy3rEc0idwnuZpiJaF5Fem/I=";
  };
  cdiOperator = pkgs.fetchurl {
    url = "https://github.com/kubevirt/containerized-data-importer/releases/download/${cdiVersion}/cdi-operator.yaml";
    hash = "sha256-nyGqGm/Kn6T0qlf0Hlx2LwOb1lZFIG+8IPaR/yOuhwM=";
  };
in
pkgs.writeShellApplication {
  name = "chalkos-controller-e2e";
  runtimeInputs = [
    pkgs.kind
    pkgs.kubectl
    pkgs.cloud-provider-kind
    pkgs.chalkos.go
    pkgs.coreutils
    pkgs.findutils
  ];
  text = ''
    if [ ! -f go.mod ] || [ ! -d test/e2e ]; then
      echo "chalkos-controller-e2e: run it in the repository's root" >&2
      exit 1
    fi
    cluster=''${E2E_CLUSTER:-chalkos-e2e}
    artifacts=''${E2E_ARTIFACTS:-$PWD/e2e-artifacts}
    kubeconfig=$(mktemp)
    export KUBECONFIG=$kubeconfig
    lb_pid=

    collect() {
      mkdir -p "$artifacts"
      kind export logs "$artifacts/kind" --name "$cluster" || true
      kubectl get -A -o yaml clusters.fleet.chalkos.dev,machinepools,machines,machineconfigs,operations \
        >"$artifacts/chalkos.yaml" || true
      kubectl get -A -o yaml provisionclasses,provisions,endpoints.fleet.chalkos.dev >"$artifacts/provisions.yaml" || true
      kubectl get -A -o yaml virtualmachines,virtualmachineinstances,datavolumes,services,pods >"$artifacts/infra.yaml" || true
      kubectl logs -n chalkos-system deploy/chalkos-controller >"$artifacts/controller.log" || true
      for pod in $(kubectl get pods -A -l kubevirt.io=virt-launcher -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{" "}{end}'); do
        kubectl logs -n "''${pod%/*}" "''${pod#*/}" -c guest-console-log >"$artifacts/console-''${pod#*/}.log" || true
      done
    }
    cleanup() {
      status=$?
      if [ "$status" -ne 0 ]; then collect; fi
      if [ -n "$lb_pid" ]; then kill "$lb_pid" || true; fi
      if [ -z "''${E2E_KEEP:-}" ]; then
        kind delete cluster --name "$cluster" || true
        # cloud-provider-kind's load balancers are containers of their own.
        docker ps -aq --filter "label=io.x-k8s.cloud-provider-kind.cluster=$cluster" | xargs -r docker rm -f || true
      fi
      rm -f "$kubeconfig"
      exit "$status"
    }
    trap cleanup EXIT

    mkdir -p "$artifacts"
    kind create cluster --name "$cluster" --config test/e2e/kind.yaml --kubeconfig "$kubeconfig" --wait 3m
    # kindnet gives each pod a /24 address behind a point-to-point veth and routes even the node's
    # own pods through the gateway. The bridge binding hands a VM that /24 by DHCP, so the VM looks
    # up the node's other pods, such as the controller, by ARP on the link. Proxy ARP on the veths
    # made from now on answers for them, as Calico does on its veths.
    docker exec "$cluster-control-plane" sysctl -w net.ipv4.conf.default.proxy_arp=1
    # LoadBalancer addresses on the kind network, reachable from this host.
    cloud-provider-kind >"$artifacts/cloud-provider-kind.log" 2>&1 &
    lb_pid=$!

    # Server-side: KubeVirt's CRD is too large for client-side apply's annotation.
    kubectl apply --server-side -f ${kubevirtOperator} -f ${cdiOperator}
    kubectl wait --for condition=Established --timeout 1m crd/kubevirts.kubevirt.io crd/cdis.cdi.kubevirt.io
    kubectl apply -f test/e2e/kubevirt-cr.yaml -f test/e2e/cdi-cr.yaml
    kubectl wait -n kubevirt kv/kubevirt --for condition=Available --timeout 15m
    kubectl wait cdi/cdi --for condition=Available --timeout 10m

    kind load image-archive ${image} --name "$cluster"
    kubectl apply -k config/default
    kubectl wait -n chalkos-system deploy/chalkos-controller --for condition=Available --timeout 5m
    kubectl apply -k examples/classes
    kubectl wait provisionclasses --all --for condition=Ready --timeout 5m

    go test -tags e2e -count 1 -timeout 120m -v ./test/e2e "$@"
  '';
}
