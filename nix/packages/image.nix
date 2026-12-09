# The controller's container image, ghcr.io/chalkos-dev/chalkos-controller:v<version>, as a Docker
# image archive that kind load image-archive, docker load and crane push read. It holds the static
# controller binary and the CA certificates and runs the binary as the user 65532, which
# /etc/passwd names nonroot. The layers are uncompressed, so crane digest --tarball computes the
# digest that crane push gives the image.
{
  lib,
  dockerTools,
  cacert,
  runCommand,
  chalkos-controller,
}:
let
  repository = "ghcr.io/chalkos-dev/chalkos-controller";
  tag = "v${chalkos-controller.version}";
  etc = runCommand "chalkos-controller-etc" { } ''
    mkdir -p $out/etc
    echo 'nonroot:x:65532:65532:nonroot:/nonexistent:/sbin/nologin' >$out/etc/passwd
    echo 'nonroot:x:65532:' >$out/etc/group
  '';
in
dockerTools.buildLayeredImage {
  name = repository;
  inherit tag;
  contents = [
    cacert
    etc
  ];
  compressor = "none";
  config = {
    Entrypoint = [ (lib.getExe chalkos-controller) ];
    User = "65532:65532";
    Env = [ "SSL_CERT_FILE=${cacert}/etc/ssl/certs/ca-bundle.crt" ];
    Labels = {
      "org.opencontainers.image.source" = "https://github.com/chalkos-dev/chalkos-controller";
      "org.opencontainers.image.version" = chalkos-controller.version;
      "org.opencontainers.image.licenses" = "Apache-2.0";
    };
  };
  passthru = { inherit repository tag; };
}
