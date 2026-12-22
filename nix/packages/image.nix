# The controller's container image as a Docker archive, for docker load, kind load image-archive and
# crane push. It contains the static binary and the CA certificates, and runs as the user nonroot
# (65532). The layers are uncompressed so that crane computes the digest the pushed image will have.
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
