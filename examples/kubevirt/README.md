# KubeVirt example

This directory runs a chalkos-k8s cluster of KubeVirt virtual machines on a kind cluster, the
management cluster. `run.sh up` creates the kind cluster, installs KubeVirt, CDI, the controller
and the two example ProvisionClasses, and applies the cluster `prod`. The controller then makes a
VM per node, installs chalkos on each and brings the cluster up. The controller's end-to-end test
runs on the same files, and the [KubeVirt guide](https://controller.chalkos.dev/guides/kubevirt/)
walks through them step by step.

| File | What it holds |
| --- | --- |
| `run.sh` | `up` and `down` |
| `versions.env` | the KubeVirt, CDI and controller releases `run.sh` installs |
| `kind.yaml` | the kind cluster: a control-plane node and three VM hosts with `/dev/kvm`, labelled for the pools |
| `kubevirt.yaml` | the KubeVirt and CDI CRs |
| `classes/` | the ProvisionClasses `kubevirt-node` and `service-lb`, with the ClusterRoles they need |
| `cluster/` | the namespace `prod`, the MachineConfigs, the Cluster, its pools and the Provisions |
| `cluster/kubeconfig.yaml` | the Operation that writes the cluster's admin kubeconfig, applied once the cluster is up |

## What it needs

An x86-64 Linux machine with Docker, read and write access to `/dev/kvm`, about 12 GiB of free
memory, 60 GB of free disk, and inotify limits of at least `fs.inotify.max_user_instances=512`
and `fs.inotify.max_user_watches=524288`: below them KubeVirt's virt-handler exits with "too many
open files", and `run.sh up` warns. On the `PATH`: kubectl, [kind](https://kind.sigs.k8s.io/) and
[cloud-provider-kind](https://github.com/kubernetes-sigs/cloud-provider-kind). With Nix,
`nix run github:chalkos-dev/chalkos-controller#kubevirt-example -- up` brings its own kind,
kubectl and cloud-provider-kind.

## Run it

```sh
examples/kubevirt/run.sh up
kubectl get chalkos -n prod   # the cluster comes up within about 40 minutes
examples/kubevirt/run.sh down
```

`up` returns once the cluster's objects are applied, and cloud-provider-kind runs on in the
background until `down`. The environment changes what it does:

| Variable | Default | Meaning |
| --- | --- | --- |
| `CLUSTER` | `chalkos-example` | the kind cluster's name |
| `CONTROLLER_IMAGE_ARCHIVE` | unset | load this image archive into kind and install `config/default` of the checkout, in place of the release's `install.yaml` |
| `SKIP_CLUSTER` | unset | stop before applying `cluster/` |
| `WORKDIR` | `$TMPDIR/<cluster>` | `run.log`, with the output of every command, and cloud-provider-kind's log and pid |

Once the cluster is up, `kubectl apply -f examples/kubevirt/cluster/kubeconfig.yaml` writes its
admin kubeconfig into the Secret `prod-kubeconfig`; the guide's
[Reach the cluster's API](https://controller.chalkos.dev/guides/kubevirt/#reach-the-clusters-api)
shows how to read it.
