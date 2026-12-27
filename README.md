# cluster-providers

[![CI](https://github.com/blairham/cluster-providers/actions/workflows/ci.yml/badge.svg)](https://github.com/blairham/cluster-providers/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/tag/blairham/cluster-providers?sort=semver&filter=v*&label=release)](https://github.com/blairham/cluster-providers/tags)
[![CodeQL](https://github.com/blairham/cluster-providers/actions/workflows/codeql.yml/badge.svg)](https://github.com/blairham/cluster-providers/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.scorecard.dev/projects/github.com/blairham/cluster-providers/badge)](https://scorecard.dev/viewer/?uri=github.com/blairham/cluster-providers)
[![Go version](https://img.shields.io/github/go-mod/go-version/blairham/cluster-providers)](go.mod)
[![Go Reference](https://pkg.go.dev/badge/github.com/blairham/cluster-providers.svg)](https://pkg.go.dev/github.com/blairham/cluster-providers)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

One contract for making, finding and connecting to Kubernetes clusters, so a tool that runs
workloads never cares which cluster sits underneath. Providers register in-process, the way
`database/sql` drivers do, and are chosen at run time by name, from a config file or a flag.

> **Status: pre-1.0.** The main module and the `chart`, `vcluster`, `k3s`, `eks` and
> `addons/chaosmesh` modules are released and tagged separately (`v0.1.0`, `vcluster/v0.0.0`, …).
> Until `v1`, breaking changes are allowed.

## What it contains

| Part | What it is |
|---|---|
| the provider contract | `Lookup` (read-only), `Ensure` (create or adopt), `Delete` (only what it owns), `Open` to a session, `Describe`, workload-identity grants, typed capabilities and typed errors |
| a registry | providers by name, each with a typed options schema, so an unknown name or a bad option is refused with the list of what is registered |
| `existing` | any kubeconfig context the caller names |
| `kind` | local clusters through the kind Go library |
| `k3s` | one k3s server in a docker container, made through the docker Engine API |
| `eks` | attaches to EKS clusters that exist; with `create: true`, creates a missing one with its managed node groups and deletes only what it created |
| `vcluster` | a virtual cluster layered on any other provider's cluster, reached through a pluggable exposure |
| add-ons | Chaos Mesh, Prometheus and service stand-ins, installable on any provider's cluster |
| conformance | a test suite every provider runs against itself |

Sessions satisfy [stack-spec](https://github.com/blairham/stack-spec)'s `engine.Session`, so any
engine built on that contract runs on any cluster from here.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Security issues go through [SECURITY.md](SECURITY.md).

## License

[Apache 2.0](LICENSE).
