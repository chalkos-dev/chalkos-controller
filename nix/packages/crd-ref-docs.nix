# crd-ref-docs, which writes the API reference (docs/reference/api.md) from the Go API types of
# the fleet.chalkos.dev kinds, chalkos's and the controller's; nixpkgs does not package it.
{
  lib,
  buildGoModule,
  fetchFromGitHub,
  chalkos,
}:
(buildGoModule.override { inherit (chalkos) go; }) rec {
  pname = "crd-ref-docs";
  version = "0.3.0";
  src = fetchFromGitHub {
    owner = "elastic";
    repo = "crd-ref-docs";
    rev = "v${version}";
    hash = "sha256-+kg9Ql6LrvQO9UJ0lBEXJpedMBpmasTwYgRg9pj8420=";
  };
  vendorHash = "sha256-lV9kMqdB4hA9v/748fJH9TnE5angryLdguAEjuMhUjM=";
  subPackages = [ "." ];
  doCheck = false;
  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-X main.version=${version}"
  ];
  meta = {
    description = "Generates API reference documentation from the Go types of Kubernetes CRDs";
    homepage = "https://github.com/elastic/crd-ref-docs";
    license = lib.licenses.asl20;
    mainProgram = "crd-ref-docs";
  };
}
