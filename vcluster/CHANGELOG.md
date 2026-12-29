# Changelog

## [0.4.1](https://github.com/blairham/cluster-providers/compare/vcluster/v0.4.0...vcluster/v0.4.1) (2026-12-29)


### Fixed

* **vcluster:** Delete waits for the host namespace to go, and Ensure waits out one being deleted ([#96](https://github.com/blairham/cluster-providers/issues/96)) ([6e678fe](https://github.com/blairham/cluster-providers/commit/6e678fe04e0529e9ddfe9b8550c1bc67aa490f93))

## [0.4.0](https://github.com/blairham/cluster-providers/compare/vcluster/v0.3.0...vcluster/v0.4.0) (2026-12-28)


### Added

* **vcluster:** node-port exposure and an exact host namespace as driver options ([#73](https://github.com/blairham/cluster-providers/issues/73)) ([fb61b4d](https://github.com/blairham/cluster-providers/commit/fb61b4dda5f3e27e236bfe227ae3c451f5b6f58c)), closes [#72](https://github.com/blairham/cluster-providers/issues/72)

## [0.3.0](https://github.com/blairham/cluster-providers/compare/vcluster/v0.2.0...vcluster/v0.3.0) (2026-12-28)


### Added

* **runtime:** register add-ons with backends and install a backend's addons ([#52](https://github.com/blairham/cluster-providers/issues/52)) ([c5fef77](https://github.com/blairham/cluster-providers/commit/c5fef77a7aa542426310c8352f49996b63f89e0f))

## [0.2.0](https://github.com/blairham/cluster-providers/compare/vcluster/v0.1.0...vcluster/v0.2.0) (2026-12-28)


### Added

* **cluster:** progress events, an add-on registry and layered drivers ([#43](https://github.com/blairham/cluster-providers/issues/43)) ([9ad88de](https://github.com/blairham/cluster-providers/commit/9ad88de1c93fdd1761807163f5836b3e0c23bf0b)), closes [#37](https://github.com/blairham/cluster-providers/issues/37)
* **vcluster:** a driver whose options choose the exposure ([#44](https://github.com/blairham/cluster-providers/issues/44)) ([05ec825](https://github.com/blairham/cluster-providers/commit/05ec825a55437cd53e218bc5bc9bb73325301ef5)), closes [#38](https://github.com/blairham/cluster-providers/issues/38)

## [0.1.0](https://github.com/blairham/cluster-providers/compare/vcluster/v0.0.0...vcluster/v0.1.0) (2026-12-26)


### Added

* **vcluster:** chart values from the caller, applied again when they change ([#35](https://github.com/blairham/cluster-providers/issues/35)) ([d2e21db](https://github.com/blairham/cluster-providers/commit/d2e21dbadffa2defc1d1448b98f5912f5da4af6d))

## 0.0.0 (2026-12-26)


### Added

* **cluster:** implement the registry, REST config and capability checks ([#2](https://github.com/blairham/cluster-providers/issues/2)) ([cc549d9](https://github.com/blairham/cluster-providers/commit/cc549d9b70fb8e9bf3ec0fbd7a86c1a4faaaf945))
* **existing:** implement the provider for a kubeconfig context ([#3](https://github.com/blairham/cluster-providers/issues/3)) ([19478e2](https://github.com/blairham/cluster-providers/commit/19478e291cea95db3b36af445e01cedc14d44efb))
* **kind:** implement the provider for local kind clusters ([#4](https://github.com/blairham/cluster-providers/issues/4)) ([0b33067](https://github.com/blairham/cluster-providers/commit/0b330674473c716af124090a28c5c69b51820660))
* propose the public API as stubs ([#1](https://github.com/blairham/cluster-providers/issues/1)) ([f11d965](https://github.com/blairham/cluster-providers/commit/f11d9650072bb7654da03d9fa7c09a4ffe906f81))
* **vcluster:** implement the layered provider and its exposures ([#7](https://github.com/blairham/cluster-providers/issues/7)) ([0c1f731](https://github.com/blairham/cluster-providers/commit/0c1f731e2db3afa3bd79612cfbc2fc52f7ec3729))
