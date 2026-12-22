# kube-apiserver and etcd for envtest, from nixpkgs so that the tests run offline.
# KUBEBUILDER_ASSETS points here.
{ pkgs }:
pkgs.linkFarm "envtest-assets" [
  {
    name = "kube-apiserver";
    path = "${pkgs.kubernetes}/bin/kube-apiserver";
  }
  {
    name = "etcd";
    path = "${pkgs.etcd}/bin/etcd";
  }
]
