# cluster-providers

[![CI](https://github.com/blairham/cluster-providers/actions/workflows/ci.yml/badge.svg)](https://github.com/blairham/cluster-providers/actions/workflows/ci.yml)
[![CodeQL](https://github.com/blairham/cluster-providers/actions/workflows/codeql.yml/badge.svg)](https://github.com/blairham/cluster-providers/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/blairham/cluster-providers/badge)](https://scorecard.dev/viewer/?uri=github.com/blairham/cluster-providers)
[![Go Reference](https://pkg.go.dev/badge/github.com/blairham/cluster-providers.svg)](https://pkg.go.dev/github.com/blairham/cluster-providers)
[![Go version](https://img.shields.io/github/go-mod/go-version/blairham/cluster-providers)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

One contract for making, finding and connecting to Kubernetes clusters, so a tool that runs
workloads never cares which cluster sits underneath. Providers register in-process, the way
`database/sql` drivers do, and are chosen at run time by name, from a config file or a flag.

> **Status: pre-1.0.** The main module and the `chart`, `vcluster`, `k3s`, `eks` and
> `addons/chaosmesh` modules are released and tagged separately (`v0.1.0`, `vcluster/v0.0.0`, …).
> Until `v1`, breaking changes are allowed.

## Why

A tool that runs workloads on Kubernetes should not have to know whether the cluster is a kind
cluster on a laptop, an EKS cluster in an account, or a virtual cluster on either. Each of those
has its own way to be made, found, connected to and torn down, and its own ways to fail. This
module puts them behind one interface with typed capabilities and typed errors, so the tool asks
for a cluster by name and gets a session, and the rules that keep it safe (reading never creates,
nothing it did not create is deleted, the current kube context is never changed) hold for every
provider.

## What works

| Part | What it is |
|---|---|
| the provider contract | `Lookup` (read-only), `Ensure` (create or adopt), `Delete` (only what it owns), `Open` to a session, `Describe`, workload-identity grants, typed capabilities and typed errors |
| a registry | providers by name, each with a typed options schema, so an unknown name or a bad option is refused with the list of what is registered |
| `existing` | any kubeconfig context the caller names |
| `kind` | local clusters through the kind Go library |
| `docker` | a Docker daemon, whose sessions are stack-spec docker sessions; attaches only |
| `k3s` | one k3s server in a docker container, made through the docker Engine API |
| `eks` | attaches to EKS clusters that exist; with `create: true`, creates a missing one with its managed node groups and deletes only what it created |
| `vcluster` | a virtual cluster layered on any other provider's cluster, reached through a pluggable exposure |
| add-ons | Chaos Mesh, Prometheus and service stand-ins, installable on any provider's cluster |
| plugins | `plugin/serve` runs a provider or add-on as a plugin binary and `plugin/dial` makes it a driver again; `k3s`, `vcluster`, `eks` and `chaosmesh` are published as plugins |
| `runtime` | brings a resolved stack-spec backend up and down: provider, vcluster layer and add-ons; and the stack engines, compiled in or plugins |
| `kube` | standalone client-go helpers: a per-environment kubeconfig store and export, REST config, server-side apply, waits, a file lock |
| conformance | a test suite every provider runs against itself |

Sessions satisfy [stack-spec](https://github.com/blairham/stack-spec)'s `engine.Session`, so any
engine built on that contract runs on any cluster from here.

## Quick start

```sh
go get github.com/blairham/cluster-providers@latest
```

```go
reg := cluster.NewRegistry()
_ = reg.Register(existing.Driver())
_ = reg.Register(kind.Driver())
_ = reg.Register(docker.Driver())

p, err := reg.Open(ctx, docker.Name(), &docker.Options{}, cluster.Settings{
	Owner: "quickstart",
	Env:   []string{"DOCKER_HOST=" + host}, // the whole environment the provider sees
})
info, err := p.Lookup(ctx, cluster.Ref{Name: docker.DefaultName()})
sess, err := p.Open(ctx, cluster.Ref{Name: docker.DefaultName()})
```

[Getting started](docs/getting-started.md) has the whole program. Run against a local Docker
daemon, it printed:

```text
providers: [docker existing kind]
open minikube: unknown cluster provider "minikube" (registered: docker, existing, kind)
lookup: provider docker, cluster default, owner ""
describe: server unix:///tmp/qs.bs4a/docker.sock
  api version: 1.54
  platform: linux/arm64
  tls: false
session kind: docker
docker endpoint: unix:///tmp/qs.bs4a/docker.sock
ensure other: docker: creating a daemon is not supported
delete default: docker: cluster "default" was not created by this caller
```

## How it runs

A tool builds a `cluster.Registry` of the providers it ships, opens one by name with its options and
a `cluster.Settings` (the owner mark, a state directory, and the whole environment of any child
process), and works through the `cluster.Provider`:

1. `Lookup` finds a cluster and never creates anything; `Ensure` creates it, or adopts it when
   asked, marking it with the owner.
2. `Open` returns a session: a kubeconfig scoped to one context and minted per use (or, for
   `docker`, the daemon's endpoint), the cluster's capabilities, and its host for a layered one.
3. `Delete` removes only what carries the caller's owner mark.

`cluster.Registry.AddTo` registers the providers with a stack-spec `backends.Registry`, so a
`backends.yaml` can choose one; `runtime.Up` then brings the resolved backend up, provider,
vcluster layer and add-ons together. A provider compiled into the tool and one launched as a
plugin are the same `cluster.Driver` to the caller. Stack engines work the same way:
`runtime.Options.Engines` are the compiled-in ones, and `Runtime.Engine` launches the plugin
`stack/engine/<name>` (stack-spec's engine plugin protocol) for any other. `AddTo` registers every
engine with the session kinds it runs on, so a backend whose engine runs on docker sessions alone
resolves to the `docker` provider with no cluster.

The library never touches the process: no environment reads, standard streams, exits, working
directory or home directory, and the current kube context is never changed. Two documented
exceptions, forced by third-party code, are in [the providers reference](docs/reference/providers.md).

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | open a provider, look up a cluster, open a session, with a small Go program |
| [Providers and add-ons](docs/reference/providers.md) | every provider's and add-on's options, and the rules each follows |
| [Modules](docs/reference/modules.md) | every package and Go module in this repository, and how they are released |
| [Go reference](https://pkg.go.dev/github.com/blairham/cluster-providers) | the package documentation |

### Known gaps

- The module is `v0` until `kind` and at least one other provider pass its conformance suite;
  until then breaking changes are allowed.
- `kind` uses the embedding program's environment for its container-runtime commands, and its
  create cannot be interrupted midway (a canceled `Ensure` returns at once; `Delete` removes the
  half-made cluster).
- A kubeconfig whose user runs an exec credential plugin runs it with the embedding program's
  environment.
- `docker` attaches only: it never creates or deletes a daemon, and supports unix and tcp
  endpoints only (ssh and npipe are refused, and plain tcp to another machine too). With no
  `host` it reads, in order, `DOCKER_HOST`, `DOCKER_CONTEXT`, then the `currentContext` in
  Docker's config (`$DOCKER_CONFIG`, else `$HOME/.docker`), all from `Settings.Env`, and falls
  back to `unix:///var/run/docker.sock`.
- `eks` attaches by default and creates only with `create: true`; it runs against a real cluster
  only in a manual or nightly workflow.
- `kube/apply` is a standalone copy of `internal/apply` that the main module has not moved to yet.

## Tests

```sh
make test   # go test -race in every module
```

No cluster and no docker: files live under `t.TempDir()`, and `HOME` and `KUBECONFIG` point there,
so a stray read is caught rather than served. Real clusters run in CI only: the `Real kind cluster`
job creates and deletes kind and k3s clusters and a virtual cluster, runs the conformance suite on
docker, k3s and kind over the plugin protocol, and installs the add-ons. `eks` runs in `eks.yml`,
on a manual or nightly trigger only.

## Contributing

Contributions are welcome; read [CONTRIBUTING.md](CONTRIBUTING.md) first. Every tool that runs on a
cluster imports this module, so open an issue before changing its public API. Contributions require
a signed [CLA](CLA.md). This project follows a [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities privately, never in a public issue; see [SECURITY.md](SECURITY.md).

Releases are signed with cosign; see [Verifying a release](SECURITY.md#verifying-a-release).

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
