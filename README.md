# cluster-providers

One contract for making, finding and connecting to Kubernetes clusters, so a tool that runs
workloads never cares which cluster sits underneath. Providers register in-process, the way
`database/sql` drivers do, and are chosen at run time by name, from a config file or a flag.

> **Status: pre-release.** The repository is set up and the code is on its way; there is nothing to
> import yet. The first release, `v0.0.0`, is the first one with an API. Until `v1`, breaking
> changes are allowed.

## What it will contain

| Part | What it is |
|---|---|
| the provider contract | `Lookup` (read-only), `Ensure` (create or adopt), `Delete` (only what it owns), `Open` to a session, `Describe`, workload-identity grants, typed capabilities and typed errors |
| a registry | providers by name, each with a typed options schema, so an unknown name or a bad option is refused with the list of what is registered |
| `existing` | any kubeconfig context the caller names |
| `kind` | local clusters through the kind Go library |
| `vcluster` | a virtual cluster layered on any other provider's cluster, reached through a pluggable exposure |
| add-ons | Chaos Mesh, Prometheus and service stand-ins, installable on any provider's cluster |
| conformance | a test suite every provider runs against itself |

Sessions satisfy [stack-spec](https://github.com/blairham/stack-spec)'s `engine.Session`, so any
engine built on that contract runs on any cluster from here.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Security issues go through [SECURITY.md](SECURITY.md).

## License

[Apache 2.0](LICENSE).
