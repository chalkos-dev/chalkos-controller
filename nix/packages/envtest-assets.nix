# The binaries envtest runs, kube-apiserver and etcd, in one directory: the go-test check and the
# development shell set KUBEBUILDER_ASSETS to it. They come from nixpkgs, so the tests run offline
# and without setup-envtest.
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
