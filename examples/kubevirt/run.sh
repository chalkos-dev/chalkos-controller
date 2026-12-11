#!/usr/bin/env bash
# run.sh up | down: the KubeVirt example on a kind cluster. up creates the kind cluster, starts
# cloud-provider-kind, installs KubeVirt, CDI, the controller and the classes, and applies the
# cluster prod; down deletes the kind cluster and stops cloud-provider-kind. The output of each
# command goes to $WORKDIR/run.log.
#
# CLUSTER                  the kind cluster's name, chalkos-example by default
# CONTROLLER_IMAGE_ARCHIVE load this image archive and install config/default of the checkout, in
#                          place of the release's install.yaml
# SKIP_CLUSTER             stop before applying cluster/
# WORKDIR                  the log and cloud-provider-kind's, $TMPDIR/<cluster> by default
# KUBECONFIG               where kind writes the cluster's kubeconfig, as kind does
set -euo pipefail

# The example's directory: the script's own, or the copy nix run .#kubevirt-example names.
dir=${KUBEVIRT_EXAMPLE_DIR:-$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)}
# shellcheck source=/dev/null
. "$dir/versions.env"
cluster=${CLUSTER:-chalkos-example}
workdir=${WORKDIR:-${TMPDIR:-/tmp}/$cluster}
log=$workdir/run.log
pidfile=$workdir/cloud-provider-kind.pid
pin='{"spec":{"template":{"spec":{"nodeSelector":{"node-role.kubernetes.io/control-plane":""}}}}}'

# quiet runs a command with its output in the log, and prints the log's end when it fails.
quiet() {
  if ! "$@" >>"$log" 2>&1; then
    echo "run.sh: $* failed; the end of $log:" >&2
    tail -n 20 "$log" >&2
    return 1
  fi
}

up() {
  # Every kind node's virt-handler watches files with inotify; below kind's recommended limits it
  # exits with "too many open files" and KubeVirt never becomes Available.
  instances=$(cat /proc/sys/fs/inotify/max_user_instances 2>/dev/null || echo 512)
  if [ "$instances" -lt 512 ]; then
    echo "run.sh: fs.inotify.max_user_instances is $instances; KubeVirt needs about 512 on four kind nodes:" >&2
    echo "  sudo sysctl -w fs.inotify.max_user_instances=512 fs.inotify.max_user_watches=524288" >&2
  fi
  mkdir -p "$workdir"
  : >"$log"
  quiet kind create cluster --name "$cluster" --config "$dir/kind.yaml" --wait 3m
  echo "kind: created cluster $cluster"

  # LoadBalancer addresses on kind's Docker network, which the host reaches. It runs on after
  # up returns, until down.
  if [ -f "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then
    echo "cloud-provider-kind: runs already (pid $(cat "$pidfile"))"
  else
    cloud-provider-kind >"$workdir/cloud-provider-kind.log" 2>&1 </dev/null &
    echo $! >"$pidfile"
    echo "cloud-provider-kind: started (pid $!, log $workdir/cloud-provider-kind.log)"
  fi

  # Server-side: KubeVirt's CRD is too large for client-side apply's annotation.
  quiet kubectl apply --server-side \
    -f "https://github.com/kubevirt/kubevirt/releases/download/$KUBEVIRT_VERSION/kubevirt-operator.yaml" \
    -f "https://github.com/kubevirt/containerized-data-importer/releases/download/$CDI_VERSION/cdi-operator.yaml"
  quiet kubectl wait --for condition=Established --timeout 1m crd/kubevirts.kubevirt.io crd/cdis.cdi.kubevirt.io
  # cdi-operator and the controller run on the control-plane node, as the pods that kubevirt.yaml
  # places do, so that draining a node that hosts VMs evicts only the VMs.
  quiet kubectl patch -n cdi deploy/cdi-operator --type merge -p "$pin"
  quiet kubectl apply -f "$dir/kubevirt.yaml"
  echo "kubevirt $KUBEVIRT_VERSION, cdi $CDI_VERSION: applied; waiting for Available"
  quiet kubectl wait -n kubevirt kv/kubevirt --for condition=Available --timeout 15m
  quiet kubectl wait cdi/cdi --for condition=Available --timeout 10m

  if [ -n "${CONTROLLER_IMAGE_ARCHIVE:-}" ]; then
    quiet kind load image-archive "$CONTROLLER_IMAGE_ARCHIVE" --name "$cluster"
    quiet kubectl apply -k "$dir/../../config/default"
    from="from $CONTROLLER_IMAGE_ARCHIVE"
  else
    quiet kubectl apply -f "https://github.com/chalkos-dev/chalkos-controller/releases/download/v$CONTROLLER_VERSION/install.yaml"
    from="from its release"
  fi
  quiet kubectl patch -n chalkos-system deploy/chalkos-controller --type merge -p "$pin"
  quiet kubectl rollout status -n chalkos-system deploy/chalkos-controller --timeout 5m
  echo "chalkos-controller $CONTROLLER_VERSION: installed $from"

  quiet kubectl apply -k "$dir/classes"
  quiet kubectl wait provisionclasses --all --for condition=Ready --timeout 5m
  echo "classes: kubevirt-node, service-lb Ready"

  if [ -n "${SKIP_CLUSTER:-}" ]; then
    return
  fi
  quiet kubectl apply -k "$dir/cluster"
  echo "cluster prod: applied; watch it with: kubectl get chalkos -n prod"
}

down() {
  if [ -f "$pidfile" ]; then
    kill "$(cat "$pidfile")" 2>/dev/null || true
    rm -f "$pidfile"
  fi
  kind delete cluster --name "$cluster" >/dev/null 2>&1 || true
  # cloud-provider-kind's load balancers are containers of their own.
  docker ps -aq --filter "label=io.x-k8s.cloud-provider-kind.cluster=$cluster" | xargs -r docker rm -f >/dev/null
  echo "kind: deleted cluster $cluster; cloud-provider-kind stopped; load balancer containers removed"
}

case ${1:-} in
up) up ;;
down) down ;;
*)
  echo "usage: run.sh up | down" >&2
  exit 2
  ;;
esac
