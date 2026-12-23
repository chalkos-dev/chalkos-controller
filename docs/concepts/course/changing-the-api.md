---
title: "Changing the API"
description: "A deep dive of the course: the stations one field of a Cluster passes in two repositories, from its Go type to the object the controller reads"
---

# Changing the API

A deep dive of [the course](../index.md#the-course), to read after
[chapter 1](clusters-as-objects.md). It takes about 35 minutes: 15 for this page and 20 for its
readings. The homework is optional.

## The problem

Chapter 1 showed that a Cluster means the same in a cluster file and in an object. That holds
because each field is written down in several places that agree: a Go type, the schema of a CRD,
the schema of a cluster file and the code between them. The places are in two repositories, and
no single build sees all of them.

A place that lacks a field does not fail as its neighbour does. An API server whose CRD lacks
the field stores the object without it. chalkctl refuses the file. The controller fails to build
the whole cluster. Each failure shows far from the change that caused it.

This page follows one field through every place: `spec.bootstrapClients` of a Cluster. It lists
the client certificates that an install presents to a node whose image carries a Bootstrap CA.
The page starts at the type in chalkos and ends at a controller that installs a node with the
field.

## The picture

Six ideas carry the mechanism:

- The kinds have two homes. Cluster, MachinePool, Machine and the other kinds that describe a
  cluster are Go types in chalkos, in `pkg/fleet/v1alpha1`, so chalkctl and the controller
  compile the same types. ProvisionClass and Provision, which the controller alone reads, are in
  `pkg/api/v1alpha1` of this repository. One scheme registers both packages as
  `fleet.chalkos.dev/v1alpha1`.
- The types and their markers are the only source of the CRDs. A marker is a comment such as
  `+kubebuilder:validation:MinLength=1`, which becomes a line of the CRD's schema.
  `nix run .#generate` writes the CRDs, the ClusterRole and the API reference, and the check
  `generated` fails when a tracked copy differs.
- The side of chalkctl is written by hand. chalkctl checks a cluster file against a JSON Schema
  in `pkg/fleet/schemas`, which refuses every field that it does not list. It decodes the file
  into the types of `pkg/fleet/fleet.go`.
- Every field has an owner. A field that names a local file belongs to chalkctl, and the API
  server refuses it with a message. A field that the controller alone reads, such as `paused`,
  is refused by chalkctl.
- The controller reads its objects through the loader of chalkctl. `pkg/fleet/kube` turns the
  objects of a Cluster into cluster documents, and `fleet.Read` checks them against the same
  schema.
- The API has one version, which is served and stored. Nothing converts an object, so a new
  controller reads what an older one wrote. A new field is optional, and its absence means the
  behaviour before the field.

### One field through its stations

The figure starts before the field exists. The Cluster `prod` waits for the node `node4`, whose
image carries a Bootstrap CA of its own, so the node accepts no installer that presents the
admin certificate. Step through the change that lets the controller install it.

<figure class="course-figure" id="fig-stations">
--8<-- "docs/concepts/course/figures/api-stations.svg"
<figcaption>The places that declare, generate, check and read one field of a Cluster, in chalkos, in chalkos-controller and in a cluster.</figcaption>
</figure>

<div class="course-steps" data-figure="fig-stations" markdown>

1. The change starts in chalkos, in `pkg/fleet/v1alpha1/cluster_types.go`. `ClusterSpec` gains
   the list `BootstrapClients`, with the marker `+optional` and the JSON name `bootstrapClients`.
   An entry has two optional fields, `file` and `secretRef`. A marker on the entry's type holds a
   CEL rule, `has(self.file) != has(self.secretRef)`, and its message:
   `a bootstrap client names exactly one of file and secretRef`.
   { data-lit="type" data-set="type=active" data-text="type-note='declares file and secretRef'" }
2. The two fields have different owners. chalkctl reads `file`, a path beside the cluster file.
   The controller reads `secretRef`, because it reads nothing from local files. The type declares
   both, and a second marker gives `file` the rule `false`. The API server then refuses the field
   wherever it is set, with a message that names the command to use. `rules_test.go` beside the
   types reads each rule out of its marker and evaluates it with CEL, without an API server.
   { data-lit="type" data-text="type-note='file: refused by the rule false'" }
3. chalkctl needs the field twice more. The schema
   `pkg/fleet/schemas/fleet.chalkos.dev_v1alpha1_Cluster.json` checks a cluster file, and
   `fleet.ClusterSpec` in `pkg/fleet/fleet.go` is what the file decodes into. No program derives
   either from the API type. The schema says the rule of step 1 in its own words: an entry has
   one property at least and one at most.
   { data-lit="twin" data-set="twin=active" data-text="twin-note='takes file and secretRef'" }
4. `pkg/fleet/kube` carries the field between the two forms. For `chalkctl cluster import`, it
   keeps a `secretRef` entry and turns a `file` entry into a `kubernetes.io/tls` Secret named
   `<cluster>-bootstrap-<index>`. The other way needs no code for this field: it writes an
   object's spec as JSON and reads that as a cluster document, so a field of the same name
   passes. It removes `paused` and `fingerprint` first, which the schema of step 3 would refuse.
   { data-lit="convert twin" data-set="convert=active" data-text="convert-note='file becomes a Secret'" }
5. chalkos merges the change and releases. Its own `nix run .#generate` wrote the deepcopy code
   of the new types and nothing else. The tag and its Go module now carry the field, and no CRD
   exists yet.
   { data-lit="release" data-set="release=active" data-text="release-note='carries the field'" }
6. The release reaches this repository as a pull request, `deps: update chalkos to <tag>`. The
   workflow `bump-upstream.yml` opens it with a script that moves `go.mod`, `go.sum`, the flake
   input, `flake.lock` and the vendor hash together. The check `lint` fails when `go.mod` and
   `flake.lock` pin different versions. The same script takes a commit that is not released yet.
   { data-lit="release f-pin pin" data-set="pin=active f-pin=active" data-text="pin-note='the release with the field'" }
7. The script ends with `nix run .#generate`. controller-gen reads both API packages, the one of
   chalkos at the version of `go.mod`, and writes the CRDs to `config/crd` and to the chart. The
   field's markers become its schema and its `x-kubernetes-validations`. crd-ref-docs writes the
   API reference from the comments above the fields, so a comment of a type is text for
   operators.
   { data-lit="pin generate f-gen crd ref" data-set="generate=active crd=active ref=active" data-text="gen-note='read both API packages' crd-note='declare the field and its rules' ref-note='has a row for the field'" }
8. The ClusterRole comes from markers of another sort, `+kubebuilder:rbac`, above the
   reconcilers. The field names a Secret, and the Machine reconciler, which installs nodes,
   carries a marker for `get` on Secrets. controller-gen merges all of them into
   `config/rbac/role.yaml`. The check `generated` runs the same command in a build and fails on
   any difference: `the generated files are stale; run nix run .#generate and commit the result`.
   { data-lit="generate f-gen rbac" data-set="rbac=active" data-text="rbac-note='lets the controller get Secrets'" }
9. `test/crd` gives the new CRDs to the API server of the test environment and creates objects
   from the Go types. `TestCELRefusals` creates a Cluster whose bootstrap client names a file and
   wants one cause, at `spec.bootstrapClients[0].file`. The round-trip tests create an object,
   read it back and compare the specs. A field that the CRD lacks comes back empty there.
   { data-lit="crd tests" data-set="tests=active" data-text="tests-note='file is refused at its path'" }
10. Now the controller can read the field. `bootstrapClients` in `pkg/controllers/bootstrap.go`
    reads the Secret of each `secretRef` entry, in order, and skips an entry without one. A
    missing Secret is a permanent error with the reason `BootstrapClientInvalid`. The install
    offers the certificates in that order, and the admin certificate last.
    { data-lit="code" data-set="code=active" data-text="code-note='offer the bootstrap clients first'" }
11. A release of the controller reaches the cluster. `install.yaml` holds the CRDs and the
    Deployment, so applying it upgrades both. Helm installs the CRDs of a chart once and never
    upgrades them, so an operator applies them before `helm upgrade`. An API server that still
    has the old CRDs stores a Cluster without `bootstrapClients`.
    { data-lit="crd f-serve apiserver code f-image controller" data-set="apiserver=active controller=active f-serve=active f-image=active" data-text="api-note='takes bootstrapClients' ctl-note='the release with the field'" }
12. The Cluster `prod` was written before the upgrade, and nothing rewrites it. The API has one
    version, so the new controller reads the object as it is stored. The list is empty, and an
    install offers the admin certificate alone, as before. `node4` still refuses.
    { data-lit="object f-read controller node" data-text="object-note='absent, as before the upgrade'" }
13. The operator stores the bootstrap client in the Secret `prod-installer` and names it in
    `spec.bootstrapClients`. The API server checks the entry against the rules of steps 1 and 2
    and stores it. The next reconcile builds the cluster through steps 4 and 3, reads the Secret
    and offers its certificate. `node4` accepts the install, and the Machine gets the event
    `BootstrapClientAccepted`.
    { data-lit="apiserver f-store object f-read controller f-install node" data-set="object=active node=active" data-text="object-note='secretRef: prod-installer' node-note='accepts the bootstrap client'" }

</div>

Three of the stations are written by hand: the API type, the type of the cluster document and
the schema of cluster files. Tests hold them together, and no generator does. A field that the
controller alone reads has a fourth place: the list `controllerFields` of `pkg/fleet/kube`, which
names the fields to remove before the schema sees them.

### A change that breaks

The steps add a field, which breaks nothing. No second version exists to convert to, so three
sorts of change can break a cluster that an older release wrote:

- A renamed or removed field. chalkos v0.30.0 replaced `files: [{machineConfigRef: {name}}]`
  with `configs: [{name}]`. The controller took the release as
  `deps!: update chalkos to v0.30.0`, and chalkctl still names the old form in its refusal.
- A field of a status that the code relies on. An object of an older release lacks it, and the
  code says what the absence means. An inventory entry without a `uid` matches no object. A run
  record without its orchestration policy is not resumed, with the reason `NotResumable`.
- A stricter rule. The API server checks a rule when an object is written, so an object that was
  stored before the rule stays as it is. That is why `bootstrapClients` skips an entry without
  a `secretRef`, although the CRD refuses `file`.

The break is announced where an operator reads it. The commit on main carries `!` in its subject,
which is the pull request's title, or a `BREAKING CHANGE:` paragraph in its body, which says
what to do before and after the upgrade. release-please copies it to the top of the release's
changelog, and before 1.0 it raises the minor version.

## Read

Read these sections in this order. They take about 20 minutes. Each one comes with something to
look for.

1. [Change the API](../../contribute/change-the-api.md), 3 minutes. Look for the three steps of
   a change to the kinds of chalkos, and for the script that makes the last one.
2. The introduction of [Kinds](../kinds.md), up to the heading "Cluster", 3 minutes. Look for the
   table of the fields that name local files, and for the message of the API server.
3. [Build and test](../../contribute/develop.md#build-and-test), 2 minutes. Look for the tests
   that run without an API server, and for what the check `generated` compares.
4. [Issuing and storing a bootstrap client](../bootstrap-clients.md#issuing-and-storing-a-bootstrap-client)
   and [Which certificate a node gets](../bootstrap-clients.md#which-certificate-a-node-gets),
   4 minutes. Look for the entry that the controller skips, and for the order of the offer.
5. [BootstrapClient](../../reference/api.md#bootstrapclient) in the API reference, 1 minute. Look
   for the sentences of the type's comments, which step 7 copied there.
6. [Install with Helm](../../get-started/install.md#install-with-helm), 2 minutes. Look for the
   command that upgrades the CRDs, and for why Helm needs it.
7. [Runs of an older controller](../runs.md#runs-of-an-older-controller), 3 minutes. Look for
   what the controller does with a record that lacks a field, and for what it asks of the
   operator.
8. [chalkos releases](../../contribute/releases.md#chalkos-releases), 2 minutes. Look for what
   starts the pull request of step 6, and for the commit type that releases the controller.

## In the code

One command generates from two repositories. `api` is the import path of chalkos's
`pkg/fleet/v1alpha1`, which Go resolves at the version of `go.mod`, and `own` is
`./pkg/api/v1alpha1`:

```sh title="nix/packages/generate.nix"
--8<-- "nix/packages/generate.nix:crds"
```

The case of the field in `TestCELRefusals` names an object, the path of the one cause and its
message. `chalkctlFile` is the start that the messages of the file fields share:

```go title="test/crd/crd_test.go"
--8<-- "test/crd/crd_test.go:refusal"
```

The reader of the field does not rely on that refusal. It skips what the rule should have kept
out:

```go title="pkg/controllers/bootstrap.go"
--8<-- "pkg/controllers/bootstrap.go:read"
```

The stations of the figure, in the order of its steps:

| Station | Where |
| --- | --- |
| The types of the shared kinds, and their markers | `pkg/fleet/v1alpha1` in chalkos |
| The tests of the rules in the markers | `rules_test.go` in both API packages |
| The types of cluster documents, and their schemas | `pkg/fleet/fleet.go`, `pkg/fleet/schemas` in chalkos |
| What chalkctl refuses in a document | `refuse` in `pkg/fleet/load.go` in chalkos |
| Objects to documents, and cluster files to objects | `kube.go`, `import.go` in `pkg/fleet/kube` in chalkos |
| The types of ProvisionClass and Provision | `pkg/api/v1alpha1/provision_types.go` |
| The bump of chalkos | `.github/scripts/bump-upstream.sh` |
| The command that generates | `nix/packages/generate.nix` |
| The checks `generated` and `lint` | `nix/checks/default.nix` |
| The CRDs and the ClusterRole | `config/crd`, `config/rbac/role.yaml` |
| Their copies in the chart | `crds` and `files/role.yaml` in `charts/chalkos-controller` |
| The CRDs against an API server | `test/crd/crd_test.go` |
| The scheme of both API packages | `newScheme` in `cmd/chalkos-controller/main.go` |
| The cluster built from its objects | `loadCluster` in `pkg/controllers/env.go` |
| The reader of the field | `pkg/controllers/bootstrap.go` |
| Records of an older release | `pkg/runrecord`, `identify` in `pkg/provision/decide.go` |

## Check yourself

Answer each question before you open it.

??? question "A change adds spec.maintenanceWindow to ClusterSpec, for the controller alone. The CRDs are generated and every test of this repository passes. An operator sets the field on the Cluster prod. What happens?"

    The API server takes the object, since its CRD declares the field. The next reconcile turns
    the object's spec into a cluster document. `controllerFields` names `paused` and
    `fingerprint` alone, so the document carries the new field, and the closed schema of cluster
    files refuses it. `Ready` of `prod` turns `False` with the reason `BuildFailed` and a
    message that ends `additional properties 'maintenanceWindow' not allowed`. The controller
    installs no node of the cluster and starts no run. The change lacked one station in
    chalkos: the field's name in `controllerFields`.

??? question "An operator upgrades the controller with helm upgrade and applies no CRDs. They then add spec.bootstrapClients to a Cluster with kubectl apply. What do they see, and what does the controller do?"

    kubectl asks the API server for strict validation, and the old CRD lacks the field, so the
    API server answers `strict decoding error: unknown field "spec.bootstrapClients"`. A client
    that does not ask for it gets the object stored without the field, and no error. Either
    way the controller finds no bootstrap client and offers the admin certificate alone. A node
    with a Bootstrap CA refuses, and its Machine shows the reason `BootstrapRefused`. The new
    controller and the old CRDs disagree about what an object may hold, which is why the CRDs go
    first.

??? question "A pull request changes one comment above a field in pkg/api/v1alpha1 and nothing else. Which check fails?"

    `generated`. The comment is the field's `description` in the CRD, in the chart's copy of the
    CRD and in the row of `docs/reference/api.md`. `nix run .#generate` would change all three,
    and the check compares what it writes with the tracked files:
    `error: the generated files are stale; run nix run .#generate and commit the result`.

??? question "A Cluster was stored by a release whose CRDs still took a bootstrap client with a file. The CRDs of today refuse that field. What happens to the object after the upgrade, and at the next install?"

    Nothing happens to the object. The API server checks the rule when an object is written,
    and with one stored version nothing rewrites it. At the next install `bootstrapClients`
    skips the entry, because it has no `secretRef`, and the install offers the other entries
    and the admin certificate. Had the function trusted the CRD to keep such entries out, it
    would have read a Secret with an empty name.

??? question "A new release records one more field in the status of the objects it applies, and decides by that field whether an object is its own. What does it find in the objects of the release before, and what are its choices?"

    The field is absent, and the Go type reads that as the empty value. The code cannot tell
    an object that it never recorded from one that an older release applied. It can guess, or
    it can refuse to act and say why. `identify` refuses: an entry without a `uid` matches no
    object, and the object is reported as a conflict until an operator removes the old
    inventory. The change that added the `uid` carried a `BREAKING CHANGE:` paragraph with
    those steps.

## Homework

Each exercise needs a checkout of chalkos-controller and Nix, and no cluster. Run the commands
in the development shell, which `nix develop` opens. It sets `KUBEBUILDER_ASSETS`, so the tests
of `test/crd` find the API server and etcd of the test environment.

### Observe: two rules on one entry

About 10 minutes. The case `a bootstrap client file` of `TestCELRefusals` creates a Cluster whose
first bootstrap client names a file, and wants one cause. Make the entry name a Secret too:

```go
s.BootstrapClients = []v1.BootstrapClient{{
	File:      &v1.BootstrapClientFile{Path: "client.pem"},
	SecretRef: &v1.LocalRef{Name: "prod-installer"},
}}
```

Write down how many causes the API server reports and the path of each. Then run the case:

```sh
go test ./test/crd -run 'TestCELRefusals/a_bootstrap_client_file'
```

??? success "What the test prints"

    ```text
    --- FAIL: TestCELRefusals (2.01s)
        --- FAIL: TestCELRefusals/a_bootstrap_client_file (2.01s)
            crd_test.go:425: causes [{Type:FieldValueInvalid Message:Invalid value: a bootstrap client names exactly one of file and secretRef Field:spec.bootstrapClients[0]} {Type:FieldValueInvalid Message:Invalid value: file is read by chalkctl; use chalkctl cluster import, which moves it into a kubernetes.io/tls Secret Field:spec.bootstrapClients[0].file}], want [{Type:FieldValueInvalid Message:Invalid value: file is read by chalkctl; use chalkctl cluster import, which moves it into a kubernetes.io/tls Secret Field:spec.bootstrapClients[0].file}]
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-controller/test/crd	4.592s
    FAIL
    ```

    Two causes. The rule on the entry's type reports at `spec.bootstrapClients[0]`, and the rule
    `false` on the field reports at `spec.bootstrapClients[0].file`. Each marker became a rule
    of its own in the CRD, at the place of its type or field, and the API server evaluates all
    of them. Undo the change afterwards.

### Read: from an object to a cluster document

About 20 minutes. The types of the shared kinds are in the Go module of chalkos. Print its
directory, at the version that `go.mod` requires:

```sh
go list -m -f '{{.Dir}}' github.com/chalkos-dev/chalkos
```

Read `Objects.Documents`, `document` and `chalkctlFields` in `pkg/fleet/kube/kube.go` there, and
`Read`, `filesOnly`, `refuse` and the start of `build` in `pkg/fleet/load.go`. Answer from the
code:

1. Which fields does `document` remove, and from which parts of a spec?
2. `Read` calls `filesOnly` on objects whose file fields the API server already refuses. Name a
   way such a field still reaches `Read`.
3. Which field that chalkctl alone reads does `filesOnly` leave alone, and what handles it in the
   controller?
4. In which order does `build` check a document? A cluster file sets `paused`. Which check
   answers, and what would the next one have said?

??? success "Answers"

    1. `paused` and `fingerprint`, the entries of `controllerFields`. `document` removes them
       from the spec and from every entry of a pool's `machines`.
    2. An object that was stored before the CRD had the rule, or one in a cluster whose CRDs
       were not upgraded with the controller.
    3. `bootstrapClients[].file`. `filesOnly` checks `files`, an image's `directory` and
       `secrets.file`. The schema takes a bootstrap client with a file, and `bootstrapClients`
       in `pkg/controllers/bootstrap.go` skips it.
    4. `refuse`, then `oneSource`, then the schema, then the decoding into the document's type.
       `refuse` answers `spec.paused is read by the chalkos controller; chalkctl refuses it`.
       The schema would have said `additional properties 'paused' not allowed`, which names no
       reason.

### Change: a field of a Provision

About 30 minutes. Give `ProvisionSpec` in `pkg/api/v1alpha1/provision_types.go` an optional
field `note`: free text of at most 64 characters, which a Provision of a pool alone may set.
Write the field with its markers, and a rule on the type with the message
`note needs a poolRef`. The rules above `ProvisionSpec` show the form.

Then add a line to `TestProvisionRules` in `test/crd/crd_test.go`, before the line that creates
the Provision `api`:

```go
refused(t, provision("noted", api.ProvisionSpec{ClusterRef: &v1.LocalRef{Name: "k"}, Note: "spare"}), "note needs a poolRef")
```

Predict what the test prints now, and run it. Then predict which tracked files
`nix run .#generate` changes, run it, and run the test again:

```sh
go test ./test/crd -run 'TestProvisionRules$'
nix run .#generate
git status --short
go test ./test/crd -run 'TestProvisionRules$'
```

??? note "A hint"

    The test builds with the new Go type at once. The API server of the test reads
    `config/crd`.

??? success "The change"

    The type gains a rule, and the struct a field:

    ```go
    // +kubebuilder:validation:XValidation:rule="!has(self.note) || has(self.poolRef)",message="note needs a poolRef"
    type ProvisionSpec struct {
    	// ...
    	// Note is free text about the Provision.
    	// +kubebuilder:validation:MaxLength=64
    	// +optional
    	Note string `json:"note,omitempty"`
    }
    ```

    The first run fails, because the API server takes the object:

    ```text
    --- FAIL: TestProvisionRules (2.01s)
        crd_test.go:327: create noted = <nil>, want an invalid error that names "note needs a poolRef"
    FAIL
    FAIL	github.com/chalkos-dev/chalkos-controller/test/crd	4.371s
    FAIL
    ```

    The CRD in `config/crd` knows neither the field nor the rule. The API server drops the
    field and stores a Provision of a cluster, which is valid. `nix run .#generate` then
    changes three generated files:

    ```text
     M charts/chalkos-controller/crds/fleet.chalkos.dev_provisions.yaml
     M config/crd/fleet.chalkos.dev_provisions.yaml
     M docs/reference/api.md
     M pkg/api/v1alpha1/provision_types.go
     M test/crd/crd_test.go
    ```

    The deepcopy code does not change, because a string needs no copying of its own. The second
    run passes. Undo everything afterwards, for example with `git restore .`.

## Next

[Chapter 2, Reading, installing and trusting nodes](reading-installing-and-trusting-nodes.md),
follows the install that step 13 ends with.
[Chapter 4, The secrets store and access](the-secrets-store-and-access.md), covers the bootstrap
clients themselves.

These pages go deeper:

- [Change the API](../../contribute/change-the-api.md) is the short form of this page for a
  contributor who knows the way.
- [API](../../reference/api.md) lists every field of every kind, as step 7 generates it.
- [Cluster files](https://chalkos.dev/reference/cluster-files/#what-chalkctl-refuses) in the
  reference of chalkos lists what chalkctl refuses, and the messages of the API server for the
  fields of chalkctl.
- [Releases](../../contribute/releases.md) describes how a commit's type and its `!` become a
  release.
