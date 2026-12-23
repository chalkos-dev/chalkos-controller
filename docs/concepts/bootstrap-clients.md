---
title: "Bootstrap clients"
description: "How the chalkos controller presents a client certificate of an image's Bootstrap CA to a node in maintenance mode"
---

# Bootstrap clients

A bootstrap client is a client certificate of an image's Bootstrap CA, with its key, which the
controller presents when it installs a node of that image. A node in maintenance mode whose image
carries a Bootstrap CA accepts an installer only with such a certificate, so a stranger on the
network cannot install it. When the Bootstrap CA is the cluster CA, the controller's admin
certificate serves and the cluster needs nothing more. When the image builder keeps a Bootstrap CA
of its own, the cluster needs a bootstrap client. chalkos's
[The Bootstrap CA in the images](https://chalkos.dev/get-started/decisions/#the-bootstrap-ca-in-the-images)
describes when an image needs one.

[The secrets store and access](course/the-secrets-store-and-access.md), a chapter of the course,
places the bootstrap clients among the other Secrets of a cluster's namespace.

## Issuing and storing a bootstrap client

The image builder issues one with `chalkbuild bootstrap-ca client`, which writes the certificate
and its key to one file:

```console
$ chalkbuild bootstrap-ca client --ca bootstrap/bootstrap-ca.pem --ca-key bootstrap/bootstrap-ca.key.age \
    --name prod-installer --out prod-installer.pem
wrote prod-installer.pem: bootstrap client prod-installer of acme bootstrap 2027, expires 2027-12-08
```

Store it in a `kubernetes.io/tls` Secret in the Cluster's namespace. The file holds both halves,
so it serves as `--cert` and as `--key`:

```sh
kubectl create secret tls prod-installer -n chalkos \
  --cert=prod-installer.pem --key=prod-installer.pem
```

Name the Secret in the Cluster's `spec.bootstrapClients`:

```yaml
apiVersion: fleet.chalkos.dev/v1alpha1
kind: Cluster
metadata: {name: site, namespace: chalkos}
spec:
  bootstrapClients:
    - secretRef: {name: prod-installer}
    - file: {path: bootstrap/prod-installer.pem}   # read by chalkctl; the controller skips it
```

## Which certificate a node gets

Before each install, the controller reads every Secret that a `secretRef` entry names and offers
their certificates in the order of the list, with its admin certificate last. The node gets the
first certificate that one of its Bootstrap CAs issued, and any node that names no Bootstrap CA
gets the admin certificate. The controller skips `file` entries, which chalkctl reads.

The controller records which Secret the node accepted in a `BootstrapClientAccepted` event:

```text
$ kubectl events -n chalkos --for machine.fleet.chalkos.dev/node4
LAST SEEN   TYPE     REASON                    OBJECT          MESSAGE
2m          Normal   FingerprintPinned         Machine/node4   trusted the node's certificate fingerprint 9f86d081… on first use; compare it with the node's console
2m          Normal   BootstrapClientAccepted   Machine/node4   the node accepts installers of the Bootstrap CA acme bootstrap 2027: presented the bootstrap client prod-installer of the Secret prod-installer
2m          Normal   InstallSent               Machine/node4   the node accepted the install and reboots into the installed image
```

A Bootstrap CA does not make the node's own certificate verifiable, so the controller still pins
and records its fingerprint, as [Trusting the node](machines.md#trusting-the-node) describes.

## When the node refuses

When the node accepts none of the certificates, the Machine turns `Failed` with reason
`BootstrapRefused`, and the message names the Bootstrap CA that the node asks for:

```text
$ kubectl get cmach node5 -n chalkos \
    -o jsonpath='{.status.conditions[?(@.type=="Installed")].message}'
the node at 192.168.1.15 refuses the controller's client certificates: the node accepts installers
of another Bootstrap CA: it accepts installers of the Bootstrap CA acme bootstrap 2037 alone, and
none of the client certificates comes from it: …; add a client of that Bootstrap CA, which
chalkbuild bootstrap-ca client issues, to the Cluster's spec.bootstrapClients as a
kubernetes.io/tls Secret
```

A Secret that is missing or holds no key pair turns the Machine `Failed` with reason
`BootstrapClientInvalid`, and one whose certificate has expired with `BootstrapClientExpired`. The
controller sends the node nothing in either case.

The controller does not watch these Secrets. An install that fails with `BootstrapRefused`,
`BootstrapClientInvalid` or `BootstrapClientExpired` stands, so the controller tries it again every
`--observe-interval` and reads the Secrets anew each time: a fixed Secret is picked up at the next
observe interval. A change to `spec.bootstrapClients` itself tries every Machine of the Cluster
again at once.

## Replacing a bootstrap client

A bootstrap client lives a year by default, so replace it before then:

```sh
kubectl create secret tls prod-installer -n chalkos \
  --cert=prod-installer.pem --key=prod-installer.pem --dry-run=client -o yaml | kubectl apply -f -
```

A node in maintenance mode has no list of revoked certificates. A bootstrap client that leaks
installs machines until it expires, and only replacing the Bootstrap CA stops it. Grant `get` on
the Secret to the controller and the image builders alone, as
[Access](access.md#who-can-read-the-secrets-store) describes for the secrets store.
