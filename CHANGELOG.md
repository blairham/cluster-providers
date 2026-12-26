# Changelog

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
