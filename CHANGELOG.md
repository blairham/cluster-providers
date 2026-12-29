# Changelog

## [0.13.0](https://github.com/blairham/cluster-providers/compare/v0.12.0...v0.13.0) (2026-12-29)


### Added

* **addons:** a Prometheus relay and an in-cluster Chaos Mesh for layered clusters ([#93](https://github.com/blairham/cluster-providers/issues/93)) ([447cb9f](https://github.com/blairham/cluster-providers/commit/447cb9f3f304626c0643c4016ec3b393ad1860fa))

## [0.12.0](https://github.com/blairham/cluster-providers/compare/v0.11.0...v0.12.0) (2026-12-29)


### Added

* prometheus add-on plugin, runtime.Attach, and add-on statuses on runtime.Env ([#88](https://github.com/blairham/cluster-providers/issues/88)) ([59c665e](https://github.com/blairham/cluster-providers/commit/59c665eaaf8b59aad1cf4209c53cea194616a21d)), closes [#87](https://github.com/blairham/cluster-providers/issues/87)
* **runtime:** uninstall only the add-ons an Up installed ([#91](https://github.com/blairham/cluster-providers/issues/91)) ([73fc32e](https://github.com/blairham/cluster-providers/commit/73fc32e7203db1850055babf965d93337ff8f70e)), closes [#90](https://github.com/blairham/cluster-providers/issues/90)

## [0.11.0](https://github.com/blairham/cluster-providers/compare/v0.10.0...v0.11.0) (2026-12-29)


### Added

* **kind:** publish node ports on this machine with Options.Ports ([#85](https://github.com/blairham/cluster-providers/issues/85)) ([9e90ce5](https://github.com/blairham/cluster-providers/commit/9e90ce5f04e88f8216f24e1383b2ab33966f0279))
* **plugin:** export session lending as plugin/session ([#84](https://github.com/blairham/cluster-providers/issues/84)) ([50b66fe](https://github.com/blairham/cluster-providers/commit/50b66fedec353bd0fd9491d7794375647591098f))

## [0.10.0](https://github.com/blairham/cluster-providers/compare/v0.9.0...v0.10.0) (2026-12-28)


### Added

* **kind:** opt-in local image registry ([#82](https://github.com/blairham/cluster-providers/issues/82)) ([f6cec63](https://github.com/blairham/cluster-providers/commit/f6cec6309207075f55fca6d0cff11f6f04db8bee))

## [0.9.0](https://github.com/blairham/cluster-providers/compare/v0.8.0...v0.9.0) (2026-12-28)


### Added

* **docker:** follow the active docker context when DOCKER_HOST is unset ([#79](https://github.com/blairham/cluster-providers/issues/79)) ([8d2470d](https://github.com/blairham/cluster-providers/commit/8d2470de24aef23866ed4321c93a182a50fe6595))

## [0.8.0](https://github.com/blairham/cluster-providers/compare/v0.7.0...v0.8.0) (2026-12-28)


### Added

* **runtime:** engines, compiled in or plugins ([#76](https://github.com/blairham/cluster-providers/issues/76)) ([03fc802](https://github.com/blairham/cluster-providers/commit/03fc8025f936a314f11652e48859a57517ad3d6c))

## [0.7.0](https://github.com/blairham/cluster-providers/compare/v0.6.0...v0.7.0) (2026-12-28)


### Added

* **vcluster:** node-port exposure and an exact host namespace as driver options ([#73](https://github.com/blairham/cluster-providers/issues/73)) ([fb61b4d](https://github.com/blairham/cluster-providers/commit/fb61b4dda5f3e27e236bfe227ae3c451f5b6f58c)), closes [#72](https://github.com/blairham/cluster-providers/issues/72)

## [0.6.0](https://github.com/blairham/cluster-providers/compare/v0.5.0...v0.6.0) (2026-12-28)


### Added

* carry the session kind through drivers, the plugin protocol and conformance ([#63](https://github.com/blairham/cluster-providers/issues/63)) ([f4be583](https://github.com/blairham/cluster-providers/commit/f4be583cbab20e2b39441ad7589721c5873d88ea))
* **docker:** a provider for a Docker daemon ([#65](https://github.com/blairham/cluster-providers/issues/65)) ([03c78af](https://github.com/blairham/cluster-providers/commit/03c78af1316087ab2e482d2748e0dddcd77cb6ae))
* plugin binaries for k3s, vcluster, eks and chaosmesh ([#55](https://github.com/blairham/cluster-providers/issues/55)) ([1dc4bd8](https://github.com/blairham/cluster-providers/commit/1dc4bd8d8410cde6ea3bd1f7769653dbd507c62b))

## [0.5.0](https://github.com/blairham/cluster-providers/compare/v0.4.0...v0.5.0) (2026-12-28)


### Added

* **runtime:** register add-ons with backends and install a backend's addons ([#52](https://github.com/blairham/cluster-providers/issues/52)) ([c5fef77](https://github.com/blairham/cluster-providers/commit/c5fef77a7aa542426310c8352f49996b63f89e0f))

## [0.4.0](https://github.com/blairham/cluster-providers/compare/v0.3.0...v0.4.0) (2026-12-28)


### Added

* **cluster:** progress events, an add-on registry and layered drivers ([#43](https://github.com/blairham/cluster-providers/issues/43)) ([9ad88de](https://github.com/blairham/cluster-providers/commit/9ad88de1c93fdd1761807163f5836b3e0c23bf0b)), closes [#37](https://github.com/blairham/cluster-providers/issues/37)
* **eks:** opt-in create and delete ([#45](https://github.com/blairham/cluster-providers/issues/45)) ([99bac98](https://github.com/blairham/cluster-providers/commit/99bac982ef68fab44520a7fd2160cf7774afa2c5)), closes [#42](https://github.com/blairham/cluster-providers/issues/42)
* **kube:** kubeconfig store and export, apply, wait and cross-process locks ([#46](https://github.com/blairham/cluster-providers/issues/46)) ([e1527d8](https://github.com/blairham/cluster-providers/commit/e1527d80e3bee2f9e9275571364e1d777a12f981))
* **plugin:** a wire protocol and SDK for providers and add-ons ([#48](https://github.com/blairham/cluster-providers/issues/48)) ([b1c0325](https://github.com/blairham/cluster-providers/commit/b1c032590fedabbc21f2583b172f263887c701af)), closes [#39](https://github.com/blairham/cluster-providers/issues/39)
* **runtime:** bring a resolved backend up and down ([#49](https://github.com/blairham/cluster-providers/issues/49)) ([6bca61a](https://github.com/blairham/cluster-providers/commit/6bca61adea1d4ee4c21ea67878b17a2757b5a165))
* **vcluster:** a driver whose options choose the exposure ([#44](https://github.com/blairham/cluster-providers/issues/44)) ([05ec825](https://github.com/blairham/cluster-providers/commit/05ec825a55437cd53e218bc5bc9bb73325301ef5)), closes [#38](https://github.com/blairham/cluster-providers/issues/38)

## [0.3.0](https://github.com/blairham/cluster-providers/compare/v0.2.0...v0.3.0) (2026-12-26)


### Added

* **vcluster:** chart values from the caller, applied again when they change ([#35](https://github.com/blairham/cluster-providers/issues/35)) ([d2e21db](https://github.com/blairham/cluster-providers/commit/d2e21dbadffa2defc1d1448b98f5912f5da4af6d))

## [0.2.0](https://github.com/blairham/cluster-providers/compare/v0.1.1...v0.2.0) (2026-12-26)


### Added

* **cluster:** node access, kind mounts and add-on outputs ([#33](https://github.com/blairham/cluster-providers/issues/33)) ([14d646b](https://github.com/blairham/cluster-providers/commit/14d646bd7787b8ab273733128b86f4e34cd65906))

## [0.1.1](https://github.com/blairham/cluster-providers/compare/v0.1.0...v0.1.1) (2026-12-26)


### Fixed

* **eks:** offer workload identity only where Pod Identity reaches a pod ([#28](https://github.com/blairham/cluster-providers/issues/28)) ([b03d50f](https://github.com/blairham/cluster-providers/commit/b03d50fe59809ab8e32400005deb4a3cc8b66b6a))

## [0.1.0](https://github.com/blairham/cluster-providers/compare/v0.0.0...v0.1.0) (2026-12-26)


### Added

* **cluster:** storage classes and zones in Capabilities ([#23](https://github.com/blairham/cluster-providers/issues/23)) ([e57a8a7](https://github.com/blairham/cluster-providers/commit/e57a8a708fde5a9c521d836401d6fbc144049407))
* **eks:** attach to existing EKS clusters, with Pod Identity grants ([#24](https://github.com/blairham/cluster-providers/issues/24)) ([87da594](https://github.com/blairham/cluster-providers/commit/87da59486cf17ad06f6b4c2982b06405ae660d93))
* **k3s:** a provider for k3s clusters in docker ([#16](https://github.com/blairham/cluster-providers/issues/16)) ([795a29a](https://github.com/blairham/cluster-providers/commit/795a29a2b4b85269398c96f4259d30eb51a6f3bb))


### Fixed

* **deps:** golang.org/x/net v0.64.0 in chart and otel v1.47.0 in k3s ([#25](https://github.com/blairham/cluster-providers/issues/25)) ([5d08310](https://github.com/blairham/cluster-providers/commit/5d0831077496d62e6b01f1419dae27caa8aca4cf))

## 0.0.0 (2026-12-24)


### Added

* **chaosmesh:** install a pinned Chaos Mesh from its vendored chart ([#10](https://github.com/blairham/cluster-providers/issues/10)) ([db4e947](https://github.com/blairham/cluster-providers/commit/db4e94724335a6bbd86cf8f3680c55d9b35a8fc9))
* **chart:** render a vendored chart to objects ([#6](https://github.com/blairham/cluster-providers/issues/6)) ([acc2d25](https://github.com/blairham/cluster-providers/commit/acc2d25f375d379c4dfa566a30b7c19029d67c29))
* **cluster:** implement the registry, REST config and capability checks ([#2](https://github.com/blairham/cluster-providers/issues/2)) ([cc549d9](https://github.com/blairham/cluster-providers/commit/cc549d9b70fb8e9bf3ec0fbd7a86c1a4faaaf945))
* **conformance:** run the contract's checks against any provider ([#11](https://github.com/blairham/cluster-providers/issues/11)) ([ffa98d8](https://github.com/blairham/cluster-providers/commit/ffa98d887955b36db0c400ba0800a4755e6f638a))
* **existing:** choose the context from the options as well as the ref ([#12](https://github.com/blairham/cluster-providers/issues/12)) ([7e2df36](https://github.com/blairham/cluster-providers/commit/7e2df361a3d4658e5790edbc817d107366ab1666))
* **existing:** implement the provider for a kubeconfig context ([#3](https://github.com/blairham/cluster-providers/issues/3)) ([19478e2](https://github.com/blairham/cluster-providers/commit/19478e291cea95db3b36af445e01cedc14d44efb))
* **kind:** implement the provider for local kind clusters ([#4](https://github.com/blairham/cluster-providers/issues/4)) ([0b33067](https://github.com/blairham/cluster-providers/commit/0b330674473c716af124090a28c5c69b51820660))
* **prometheus:** implement the metrics add-on ([#8](https://github.com/blairham/cluster-providers/issues/8)) ([51e60bb](https://github.com/blairham/cluster-providers/commit/51e60bb2f9f41a2d770e31213a4335e3b2f029c5))
* propose the public API as stubs ([#1](https://github.com/blairham/cluster-providers/issues/1)) ([f11d965](https://github.com/blairham/cluster-providers/commit/f11d9650072bb7654da03d9fa7c09a4ffe906f81))
* **slot:** implement Lease-per-slot claims ([#5](https://github.com/blairham/cluster-providers/issues/5)) ([9124e7a](https://github.com/blairham/cluster-providers/commit/9124e7af81f3b0189f0fcfa023c135b2c6386b2b))
* **standins:** run Redis and Kafka stand-ins with optional TLS and auth ([#9](https://github.com/blairham/cluster-providers/issues/9)) ([efbeb1d](https://github.com/blairham/cluster-providers/commit/efbeb1d9763ea4fd1196cb45664d556ebd7aad44))
* **vcluster:** implement the layered provider and its exposures ([#7](https://github.com/blairham/cluster-providers/issues/7)) ([0c1f731](https://github.com/blairham/cluster-providers/commit/0c1f731e2db3afa3bd79612cfbc2fc52f7ec3729))

## Changelog

All notable changes to cluster-providers are recorded here. A release's notes are its section here.
release-please writes every section, the first (0.0.0) included, from the Conventional Commit
titles of the pull requests it carries (see CONTRIBUTING.md); edit a title, not this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Pre-stable releases (`v0.x.y`)
make no API-stability promise.
