# Changelog

## [0.9.3](https://github.com/chalkos-dev/chalkos-controller/compare/v0.9.2...v0.9.3) (2026-12-27)


### Dependencies

* update chalkos to v0.42.0 ([#167](https://github.com/chalkos-dev/chalkos-controller/issues/167)) ([4d8d8bb](https://github.com/chalkos-dev/chalkos-controller/commit/4d8d8bb4096e589bab707eb7fe97f2121b5b2a4f))

## [0.9.2](https://github.com/chalkos-dev/chalkos-controller/compare/v0.9.1...v0.9.2) (2026-12-24)


### Bug Fixes

* refuse a ProvisionClass that reads a Secret through an externalRef ([#164](https://github.com/chalkos-dev/chalkos-controller/issues/164)) ([e93c800](https://github.com/chalkos-dev/chalkos-controller/commit/e93c8009753d70c0a2163f678a0f7717e16dcdca))
* send no install to a server that only claims maintenance mode ([#163](https://github.com/chalkos-dev/chalkos-controller/issues/163)) ([071c826](https://github.com/chalkos-dev/chalkos-controller/commit/071c82637703e508221c346b20b1862efd986fdf))


### Dependencies

* update chalkos to v0.40.2 ([#157](https://github.com/chalkos-dev/chalkos-controller/issues/157)) ([070bac1](https://github.com/chalkos-dev/chalkos-controller/commit/070bac147ad7df39f6d79b26d0857a3d3785fcb3))
* update chalkos to v0.40.3 ([#165](https://github.com/chalkos-dev/chalkos-controller/issues/165)) ([b695679](https://github.com/chalkos-dev/chalkos-controller/commit/b6956797071ae1611c5c58d123c7de24f721cb8e))

## [0.9.1](https://github.com/chalkos-dev/chalkos-controller/compare/v0.9.0...v0.9.1) (2026-12-23)


### Bug Fixes

* **provision:** keep the recorded members if the cache is stale ([#153](https://github.com/chalkos-dev/chalkos-controller/issues/153)) ([5f13d3f](https://github.com/chalkos-dev/chalkos-controller/commit/5f13d3f3e6c395148b92d32911f094aa61bf6845)), closes [#120](https://github.com/chalkos-dev/chalkos-controller/issues/120)


### Dependencies

* update chalkos to v0.40.0 ([#155](https://github.com/chalkos-dev/chalkos-controller/issues/155)) ([e86b8cc](https://github.com/chalkos-dev/chalkos-controller/commit/e86b8ccd899caa423a6bba38bcc494a0d9ccdc90))

## [0.9.0](https://github.com/chalkos-dev/chalkos-controller/compare/v0.8.1...v0.9.0) (2026-12-22)


### Features

* **images:** support references that name an index of several architectures ([#150](https://github.com/chalkos-dev/chalkos-controller/issues/150)) ([c509808](https://github.com/chalkos-dev/chalkos-controller/commit/c50980812aa6cf3257e13d069ca9746b1d3817bc))


### Bug Fixes

* **operations:** do not start an ended Operation again ([#151](https://github.com/chalkos-dev/chalkos-controller/issues/151)) ([b8aaf7c](https://github.com/chalkos-dev/chalkos-controller/commit/b8aaf7ca1b1f401f6c5114904246b8e6bbd98ac8))

## [0.8.1](https://github.com/chalkos-dev/chalkos-controller/compare/v0.8.0...v0.8.1) (2026-12-22)


### Bug Fixes

* **runs:** read run records of controllers up to v0.8.0 ([#145](https://github.com/chalkos-dev/chalkos-controller/issues/145)) ([eb1350a](https://github.com/chalkos-dev/chalkos-controller/commit/eb1350a718044f0162b0185ed4969783965be584))


### Dependencies

* update chalkos to v0.38.0 ([#142](https://github.com/chalkos-dev/chalkos-controller/issues/142)) ([2f3d968](https://github.com/chalkos-dev/chalkos-controller/commit/2f3d9685827b8ccc19970f362ef2c1c30e00978d))

## [0.8.0](https://github.com/chalkos-dev/chalkos-controller/compare/v0.7.1...v0.8.0) (2026-12-14)


### ⚠ BREAKING CHANGES

* **provision:** Provisions made by an earlier release have no uids in their inventory. The controller reports their objects as conflicts and removal waits on them. Let Provision deletions in progress finish before upgrading. After upgrading, remove the status.inventory of each such Provision that is not being deleted; the next pass records the uid of every object the Provision applied.

### Bug Fixes

* **controllers:** foreground pool deletion and the remove finalizer from install ([#122](https://github.com/chalkos-dev/chalkos-controller/issues/122)) ([46de3ff](https://github.com/chalkos-dev/chalkos-controller/commit/46de3ff9c711f29ce2cdb0ca3ec473974c7eb040))
* **controllers:** read cluster Leases past the cache and free them before a job's end ([#123](https://github.com/chalkos-dev/chalkos-controller/issues/123)) ([90349d2](https://github.com/chalkos-dev/chalkos-controller/commit/90349d2252d5bd08bc1ca9da782ef0fd3487dcf6))
* **controllers:** tie machine reads and pool writes to the Machine they were made for ([#135](https://github.com/chalkos-dev/chalkos-controller/issues/135)) ([a1c0ecb](https://github.com/chalkos-dev/chalkos-controller/commit/a1c0ecbed8d75e76680c28be2bdc1e5a7ba75034))
* **provision:** identify inventory objects by uid and by group, kind and name ([#136](https://github.com/chalkos-dev/chalkos-controller/issues/136)) ([2d3970a](https://github.com/chalkos-dev/chalkos-controller/commit/2d3970a887d444950aa9cf85b0946877455b3863))


### Dependencies

* update chalkos to v0.35.0 ([#112](https://github.com/chalkos-dev/chalkos-controller/issues/112)) ([f529328](https://github.com/chalkos-dev/chalkos-controller/commit/f52932893d49b4f529adcea203a613b6a7c20ec5))
* update chalkos to v0.36.0 ([#114](https://github.com/chalkos-dev/chalkos-controller/issues/114)) ([07c1fda](https://github.com/chalkos-dev/chalkos-controller/commit/07c1fdaec2dc12d4a67d374491a81c4ef3224ca9))
* update chalkos to v0.36.1 ([#126](https://github.com/chalkos-dev/chalkos-controller/issues/126)) ([a416f86](https://github.com/chalkos-dev/chalkos-controller/commit/a416f8653ff841f46971493ba3c01c2262527b63))
* update chalkos to v0.37.0 ([#139](https://github.com/chalkos-dev/chalkos-controller/issues/139)) ([ec1892e](https://github.com/chalkos-dev/chalkos-controller/commit/ec1892e9aa774f474947947345a2afa655b706dc))

## [0.7.1](https://github.com/chalkos-dev/chalkos-controller/compare/v0.7.0...v0.7.1) (2026-12-12)


### Bug Fixes

* **ops:** allow a disrupt Operation's disruptive gates where the rollout does ([#110](https://github.com/chalkos-dev/chalkos-controller/issues/110)) ([b765866](https://github.com/chalkos-dev/chalkos-controller/commit/b7658668d196d08184311b2b4e979f70860d1454))

## [0.7.0](https://github.com/chalkos-dev/chalkos-controller/compare/v0.6.3...v0.7.0) (2026-12-11)


### Features

* disrupt requests hold a Machine through a disruption Operation ([#104](https://github.com/chalkos-dev/chalkos-controller/issues/104)) ([b2e5417](https://github.com/chalkos-dev/chalkos-controller/commit/b2e54175159151797b3c961adef31c7d27bf009b))
* **examples:** evacuate a KubeVirt host through a replacement ([#107](https://github.com/chalkos-dev/chalkos-controller/issues/107)) ([9258e55](https://github.com/chalkos-dev/chalkos-controller/commit/9258e55091a4dbd6a7da0441c5fbd61aa446bbb8))
* **provision:** re-render a Provision when an object its class reads changes ([#100](https://github.com/chalkos-dev/chalkos-controller/issues/100)) ([ab61952](https://github.com/chalkos-dev/chalkos-controller/commit/ab619520e48e1e8f2f2371ca6a5c08375146ae7b))
* **provision:** replace a provisioned machine whose address changed ([#105](https://github.com/chalkos-dev/chalkos-controller/issues/105)) ([1698f57](https://github.com/chalkos-dev/chalkos-controller/commit/1698f574a77d7e6f195e660d334827766be87ef5))
* **provision:** replace one member per pool at a time, once its replacement joined ([#103](https://github.com/chalkos-dev/chalkos-controller/issues/103)) ([7480093](https://github.com/chalkos-dev/chalkos-controller/commit/7480093a25004d8be8f0a7ae7e71e19bd228b9bd))


### Bug Fixes

* **provision:** accept map values in class schemas ([#101](https://github.com/chalkos-dev/chalkos-controller/issues/101)) ([7991ebe](https://github.com/chalkos-dev/chalkos-controller/commit/7991ebe318f1354c947c1396dccc38a02bf88464))


### Dependencies

* update chalkos to v0.33.1 ([#98](https://github.com/chalkos-dev/chalkos-controller/issues/98)) ([d1890e4](https://github.com/chalkos-dev/chalkos-controller/commit/d1890e4badc616df1b3f32f51dd479685ca25edc))
* update chalkos to v0.34.0 ([#102](https://github.com/chalkos-dev/chalkos-controller/issues/102)) ([1c5ce87](https://github.com/chalkos-dev/chalkos-controller/commit/1c5ce87c365faf2eae907ba47085cf5b49a9b369))

## [0.6.3](https://github.com/chalkos-dev/chalkos-controller/compare/v0.6.2...v0.6.3) (2026-12-11)


### Dependencies

* update chalkos to v0.33.0 ([#88](https://github.com/chalkos-dev/chalkos-controller/issues/88)) ([4a01886](https://github.com/chalkos-dev/chalkos-controller/commit/4a01886d5bababd0089eca42d92c48308f01ca05))

## [0.6.2](https://github.com/chalkos-dev/chalkos-controller/compare/v0.6.1...v0.6.2) (2026-12-11)


### Bug Fixes

* **controllers:** read a cluster's nodes again when its run ends ([#80](https://github.com/chalkos-dev/chalkos-controller/issues/80)) ([4e8c901](https://github.com/chalkos-dev/chalkos-controller/commit/4e8c9014bfae34f859bba0ee9945facbb605402c))


### Dependencies

* update chalkos to v0.32.1 ([#85](https://github.com/chalkos-dev/chalkos-controller/issues/85)) ([b879c7e](https://github.com/chalkos-dev/chalkos-controller/commit/b879c7ee0c9ad83e63b5bd3ac67227aeb211b73f))

## [0.6.1](https://github.com/chalkos-dev/chalkos-controller/compare/v0.6.0...v0.6.1) (2026-12-10)


### Bug Fixes

* **controllers:** name spec.rollout.allowDisruption when a gate refuses ([#77](https://github.com/chalkos-dev/chalkos-controller/issues/77)) ([de5120d](https://github.com/chalkos-dev/chalkos-controller/commit/de5120d6d2613f18c502aff1d775e51872f775fb))
* **controllers:** name the retry time and count a resumed run's nodes ([#76](https://github.com/chalkos-dev/chalkos-controller/issues/76)) ([a680984](https://github.com/chalkos-dev/chalkos-controller/commit/a6809843d30b9b88307692d748175ea7439d640d))
* **e2e:** unload the runner's AppArmor profile for passt ([#72](https://github.com/chalkos-dev/chalkos-controller/issues/72)) ([eba7e33](https://github.com/chalkos-dev/chalkos-controller/commit/eba7e33501a277abc81af5166759b24fd16abbc8))


### Dependencies

* update chalkos to v0.32.0 ([#78](https://github.com/chalkos-dev/chalkos-controller/issues/78)) ([a4a8273](https://github.com/chalkos-dev/chalkos-controller/commit/a4a82736ca29306d555d75a3ddceba3623ca0f3a))

## [0.6.0](https://github.com/chalkos-dev/chalkos-controller/compare/v0.5.0...v0.6.0) (2026-12-10)


### ⚠ BREAKING CHANGES

* update chalkos to v0.30.0 ([#70](https://github.com/chalkos-dev/chalkos-controller/issues/70))

### Dependencies

* update chalkos to v0.30.0 ([#70](https://github.com/chalkos-dev/chalkos-controller/issues/70)) ([be17166](https://github.com/chalkos-dev/chalkos-controller/commit/be171669b585983d9c74c27d445cf4613cb6af7f))

## [0.5.0](https://github.com/chalkos-dev/chalkos-controller/compare/v0.4.0...v0.5.0) (2026-12-10)


### Features

* **controllers:** read images through each node's mirrors ([#67](https://github.com/chalkos-dev/chalkos-controller/issues/67)) ([288c36c](https://github.com/chalkos-dev/chalkos-controller/commit/288c36cdbe86a2403d94d8977190433f9cb9f39b))
* **examples:** join kubevirt-node VMs to the pod network with passt ([#66](https://github.com/chalkos-dev/chalkos-controller/issues/66)) ([bbd6da1](https://github.com/chalkos-dev/chalkos-controller/commit/bbd6da1a6de315246222bd353fc761c2bc356800))

## [0.4.0](https://github.com/chalkos-dev/chalkos-controller/compare/v0.3.2...v0.4.0) (2026-12-09)


### Features

* **release:** release a paused cluster on request ([#63](https://github.com/chalkos-dev/chalkos-controller/issues/63)) ([0e07a87](https://github.com/chalkos-dev/chalkos-controller/commit/0e07a87092c665c6413eb991606680daa8a579fb))


### Bug Fixes

* start no Operation on a paused cluster ([#60](https://github.com/chalkos-dev/chalkos-controller/issues/60)) ([db233bf](https://github.com/chalkos-dev/chalkos-controller/commit/db233bf807a03bea42f19d1fb4b846cf1eea8260))

## [0.3.2](https://github.com/chalkos-dev/chalkos-controller/compare/v0.3.1...v0.3.2) (2026-12-09)


### Bug Fixes

* have a node installed after the bootstrap join its cluster ([49ba3cf](https://github.com/chalkos-dev/chalkos-controller/commit/49ba3cf0bc0ad934f92a6490f0fc3abb59fbe1e3))
* hold a Machine with the remove finalizer from its first read ([49ba3cf](https://github.com/chalkos-dev/chalkos-controller/commit/49ba3cf0bc0ad934f92a6490f0fc3abb59fbe1e3))

## [0.3.1](https://github.com/chalkos-dev/chalkos-controller/compare/v0.3.0...v0.3.1) (2026-12-09)


### Bug Fixes

* **release:** keep the chart's versions in step with the release ([#54](https://github.com/chalkos-dev/chalkos-controller/issues/54)) ([daa7d12](https://github.com/chalkos-dev/chalkos-controller/commit/daa7d123b8490725dc1a571e640a4fed47c79d24))

## [0.3.0](https://github.com/chalkos-dev/chalkos-controller/compare/v0.2.0...v0.3.0) (2026-12-09)


### ⚠ BREAKING CHANGES

* keep the KubeVirt classes as examples, not release assets ([#51](https://github.com/chalkos-dev/chalkos-controller/issues/51))

### Features

* **chart:** add a Helm chart of the controller ([#53](https://github.com/chalkos-dev/chalkos-controller/issues/53)) ([621afe8](https://github.com/chalkos-dev/chalkos-controller/commit/621afe852e384d8f8c187b768e189d94020ed42e))


### Code Refactoring

* keep the KubeVirt classes as examples, not release assets ([#51](https://github.com/chalkos-dev/chalkos-controller/issues/51)) ([74e07fe](https://github.com/chalkos-dev/chalkos-controller/commit/74e07fe553c2f6ccdfeeab44085ee31d25ac7b34))

## [0.2.0](https://github.com/chalkos-dev/chalkos-controller/compare/v0.1.0...v0.2.0) (2026-12-09)


### Features

* build a cluster with its Endpoint objects and require replicas on pool Provisions ([#46](https://github.com/chalkos-dev/chalkos-controller/issues/46)) ([5bd2eb6](https://github.com/chalkos-dev/chalkos-controller/commit/5bd2eb66620193d7d5914a9286dd083a80479e90))
* build a container image and install manifests ([#39](https://github.com/chalkos-dev/chalkos-controller/issues/39)) ([92624d0](https://github.com/chalkos-dev/chalkos-controller/commit/92624d0a4cce2337b794029a38b5a8db57efbc49))
* **provision:** add the provision kinds and decide a Provision's members ([#40](https://github.com/chalkos-dev/chalkos-controller/issues/40)) ([c6efa79](https://github.com/chalkos-dev/chalkos-controller/commit/c6efa79be921c9c3c055129453baf17896b633df))
* **provision:** apply a graph's objects and remove them in order ([#43](https://github.com/chalkos-dev/chalkos-controller/issues/43)) ([2d74a32](https://github.com/chalkos-dev/chalkos-controller/commit/2d74a32c6b53798b28edea64193964bc7589f39b))
* **provision:** evaluate a class's graph with KRO ([#42](https://github.com/chalkos-dev/chalkos-controller/issues/42)) ([228e5c4](https://github.com/chalkos-dev/chalkos-controller/commit/228e5c4d3e8c6cd5465fab7df42c9c928e973ed7))
* reconcile ProvisionClasses and Provisions ([#45](https://github.com/chalkos-dev/chalkos-controller/issues/45)) ([d643ff1](https://github.com/chalkos-dev/chalkos-controller/commit/d643ff181cf32ec4766886cfaec8881191b26285))
* ship the kubevirt-node and service-lb classes ([#44](https://github.com/chalkos-dev/chalkos-controller/issues/44)) ([ab2ef90](https://github.com/chalkos-dev/chalkos-controller/commit/ab2ef90f6a1a3461c19ced4a2382d87f2c87599e))


### Bug Fixes

* **nix:** match the image reference of install.yaml exactly ([#48](https://github.com/chalkos-dev/chalkos-controller/issues/48)) ([2bd5ae8](https://github.com/chalkos-dev/chalkos-controller/commit/2bd5ae80196a423e7b5771b0eece6800b04b22ac))

## 0.1.0 (2026-12-09)


### ⚠ BREAKING CHANGES

* manage each Cluster on its own, without the Fleet ([#25](https://github.com/chalkos-dev/chalkos-controller/issues/25))

### Features

* API types and CRDs for fleets, clusters, pools and machines ([#1](https://github.com/chalkos-dev/chalkos-controller/issues/1)) ([dbbf4ed](https://github.com/chalkos-dev/chalkos-controller/commit/dbbf4ed9579692b3d5c1341ba488905f38f34e1a))
* build the fleet from objects and create machines from pools ([#3](https://github.com/chalkos-dev/chalkos-controller/issues/3)) ([f36e000](https://github.com/chalkos-dev/chalkos-controller/commit/f36e0000def367f8dae74c0f18188a130a98b054))
* compare the image a node runs with its pool's ([#15](https://github.com/chalkos-dev/chalkos-controller/issues/15)) ([a9d6ebb](https://github.com/chalkos-dev/chalkos-controller/commit/a9d6ebb7eded31e996b15ebc9e0dba658d3a7245))
* decide when a cluster needs a run ([#16](https://github.com/chalkos-dev/chalkos-controller/issues/16)) ([7029f21](https://github.com/chalkos-dev/chalkos-controller/commit/7029f21ffe983bfa5b35e530722e463d43e1bdde))
* decide when an Operation runs ([#29](https://github.com/chalkos-dev/chalkos-controller/issues/29)) ([0d2897e](https://github.com/chalkos-dev/chalkos-controller/commit/0d2897e2a6123953bd9c3eda34b4e1e6143983c8))
* execute a cluster's run through the chalkos SDK ([#17](https://github.com/chalkos-dev/chalkos-controller/issues/17)) ([c059f82](https://github.com/chalkos-dev/chalkos-controller/commit/c059f8258d4b832d2e14d0b526e202724690b219))
* install nodes from maintenance mode ([#12](https://github.com/chalkos-dev/chalkos-controller/issues/12)) ([15c5770](https://github.com/chalkos-dev/chalkos-controller/commit/15c5770fca311a9322ac5004e0d4ada330257bf7))
* install with the Cluster's bootstrap client Secrets ([#26](https://github.com/chalkos-dev/chalkos-controller/issues/26)) ([d20141b](https://github.com/chalkos-dev/chalkos-controller/commit/d20141b8a1ac98bbc5274a8052062ad8a035cbda))
* keep a fleet's secrets in a Kubernetes Secret ([#7](https://github.com/chalkos-dev/chalkos-controller/issues/7)) ([3871190](https://github.com/chalkos-dev/chalkos-controller/commit/3871190f349aac193e57b5dbe0279508e09f8e5d))
* manage each Cluster on its own, without the Fleet ([#25](https://github.com/chalkos-dev/chalkos-controller/issues/25)) ([cb6d9e1](https://github.com/chalkos-dev/chalkos-controller/commit/cb6d9e1f427d6feec449023b964a339493124576))
* **ops:** revoke, retire, unrevoke, prune and remove through Operations ([f940ca7](https://github.com/chalkos-dev/chalkos-controller/commit/f940ca7d4de100023b0e7b2b5385e97ebdae138d))
* **ops:** rotate a cluster's CA, node issuer or materials through Operations ([9355e56](https://github.com/chalkos-dev/chalkos-controller/commit/9355e56591f9f1bf50de784f69f82b2558f6b86f))
* read installed nodes into their Machines ([#9](https://github.com/chalkos-dev/chalkos-controller/issues/9)) ([6941c0c](https://github.com/chalkos-dev/chalkos-controller/commit/6941c0cfedbbb3e9dce59ab136ee2db8a87d4d22))
* remove a deleted Machine and retire its name ([#37](https://github.com/chalkos-dev/chalkos-controller/issues/37)) ([81fa827](https://github.com/chalkos-dev/chalkos-controller/commit/81fa8273e8d2bc3b5f7ec22d7cc813292f48657b))
* renew certificates and run flavor operations through Operations ([#33](https://github.com/chalkos-dev/chalkos-controller/issues/33)) ([b764b5d](https://github.com/chalkos-dev/chalkos-controller/commit/b764b5dbf29eee030eac3cfb79cd96c4edab2949))
* renew due certificates and retry pending revocations ([#36](https://github.com/chalkos-dev/chalkos-controller/issues/36)) ([eb8b69c](https://github.com/chalkos-dev/chalkos-controller/commit/eb8b69cbeea1fdaf73e069b2d3da76a5d9de7cca))
* revoke, retire, unrevoke, prune and remove through Operations ([#31](https://github.com/chalkos-dev/chalkos-controller/issues/31)) ([f940ca7](https://github.com/chalkos-dev/chalkos-controller/commit/f940ca7d4de100023b0e7b2b5385e97ebdae138d))
* rotate through Operations ([#30](https://github.com/chalkos-dev/chalkos-controller/issues/30)) ([9355e56](https://github.com/chalkos-dev/chalkos-controller/commit/9355e56591f9f1bf50de784f69f82b2558f6b86f))
* run config delivery and upgrades under the cluster's Lease ([#20](https://github.com/chalkos-dev/chalkos-controller/issues/20)) ([e8d75df](https://github.com/chalkos-dev/chalkos-controller/commit/e8d75dfd2ef113eaf00cd3ccd2b8758fe0bad28a))
* run Operations under their cluster's Lease ([#35](https://github.com/chalkos-dev/chalkos-controller/issues/35)) ([6933854](https://github.com/chalkos-dev/chalkos-controller/commit/6933854e98b475b594572bdb95df358ad878dec5))
* serve Operations and authorize each kind ([#28](https://github.com/chalkos-dev/chalkos-controller/issues/28)) ([18f5cf5](https://github.com/chalkos-dev/chalkos-controller/commit/18f5cf53312aa0138ea89ba56f4179ac2b41a551))
* take the fleet API from chalkos and resolve kubernetes:// Secret sources ([#5](https://github.com/chalkos-dev/chalkos-controller/issues/5)) ([52dca91](https://github.com/chalkos-dev/chalkos-controller/commit/52dca91b61b04c1f268b0234281fd3937b0ef285))


### Bug Fixes

* bring a cluster up only for a new delivery ([#19](https://github.com/chalkos-dev/chalkos-controller/issues/19)) ([f07dfaf](https://github.com/chalkos-dev/chalkos-controller/commit/f07dfaf57f648afc97dfb9cf50b52e9b0364ca08))
* follow-ups to running config delivery and upgrades ([#21](https://github.com/chalkos-dev/chalkos-controller/issues/21)) ([43437d4](https://github.com/chalkos-dev/chalkos-controller/commit/43437d4c0232c201dc38840028851bc18fa4c7e1))
* guard the managed secrets store and retry write conflicts quietly ([#8](https://github.com/chalkos-dev/chalkos-controller/issues/8)) ([e423298](https://github.com/chalkos-dev/chalkos-controller/commit/e4232980a47aabfecf696e29d5768787ad2527bb))
* keep dead nodes from starving the controller and retry status conflicts ([#11](https://github.com/chalkos-dev/chalkos-controller/issues/11)) ([d716358](https://github.com/chalkos-dev/chalkos-controller/commit/d716358c568b39a08df7686990303d675f78d545))
* **ops:** end a begun rotation once the store records another target ([#34](https://github.com/chalkos-dev/chalkos-controller/issues/34)) ([09ec538](https://github.com/chalkos-dev/chalkos-controller/commit/09ec538bda8a12966766b6bd5ecd655553d0794a))
* read bootstrap client Secrets without a watch and install no unknown certificate at an installed machine ([#27](https://github.com/chalkos-dev/chalkos-controller/issues/27)) ([5fd9e4d](https://github.com/chalkos-dev/chalkos-controller/commit/5fd9e4d864b8ceb248c0b29be6c8c75c4a367832))
* reconcile the whole namespace and keep machine status current ([#4](https://github.com/chalkos-dev/chalkos-controller/issues/4)) ([1d92399](https://github.com/chalkos-dev/chalkos-controller/commit/1d923994a62c93e30e4dbff9564440baddf244ec))
* return reconcile errors alone, keep generation tidy and bump chalkos ([#6](https://github.com/chalkos-dev/chalkos-controller/issues/6)) ([f4b51bf](https://github.com/chalkos-dev/chalkos-controller/commit/f4b51bf4de345f83a7797130023f7954b1877803))
* scrub quoted Secret values and verify a preset fingerprint before dialling ([#13](https://github.com/chalkos-dev/chalkos-controller/issues/13)) ([4f77bd2](https://github.com/chalkos-dev/chalkos-controller/commit/4f77bd26f99b50744220b539f98b97d029b7b625))
* take a stopped run as done when its nodes match; elect a leader by default ([#23](https://github.com/chalkos-dev/chalkos-controller/issues/23)) ([d33bb45](https://github.com/chalkos-dev/chalkos-controller/commit/d33bb45a53c5bd99eeda5c1ae1b83315c3b6be08))
* wait after a run that failed to start, and after a run that succeeded ([#18](https://github.com/chalkos-dev/chalkos-controller/issues/18)) ([28bf5f0](https://github.com/chalkos-dev/chalkos-controller/commit/28bf5f06915fa55da3ad21b67634bd0e3d2226c9))
