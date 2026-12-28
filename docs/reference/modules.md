# Packages and modules

The repository holds several Go modules. The modules other than the main one carry what the main
one must not: the Helm SDK, (`k3s`) the docker Engine API client, or (`eks`) the AWS SDK. `kube` is
the exception: it does not require the main module at all, so a tool can use it without the
provider contract.

| Path | Module | What it is |
| --- | --- | --- |
| `cluster/` | main | the contract: `Provider`, `Session`, `Capabilities`, grants, typed errors, `Driver` and `Registry`; `LayeredDriver` and `Registry.OpenOn` for a provider opened on a host; `Event`, `WithProgress` and `Report`, the progress of long operations carried in the context; `NodeAccess`, the optional session interface naming a local cluster's node containers; `KindedDriver` and `SessionKindOf`, a driver whose sessions are not Kubernetes ones, which `Registry.AddTo` names in the backends entry so `Resolve` refuses an engine, vcluster layer or add-on that cannot use them |
| `existing/` | main | provider for a kubeconfig context the caller names |
| `docker/` | main | provider for a Docker daemon, whose sessions are stack-spec docker sessions; attaches only |
| `kind/` | main | provider for kind clusters, through the kind Go library |
| `slot/` | main | the Lease-per-slot claim primitive |
| `addon/` | main | the add-on interface; `Driver` and `Registry`, and `Registry.AddTo`, which registers them with a backends registry; `Outputter`, the optional interface for the values and stand-in services an add-on offers |
| `addons/prometheus/`, `addons/standins/` | main | add-ons with plain manifests, each with a `Driver` |
| `conformance/` | main | the suite every provider runs against itself, by its driver's session kind; `Addon`, the suite every add-on runs |
| `chart/` | own | renders a vendored Helm chart to objects; no releases, no fetching |
| `vcluster/` | own | the layered provider, its `Exposure`, and `Driver()`, a `cluster.LayeredDriver` whose options choose the exposure as data |
| `k3s/` | own | provider for k3s clusters, one server in one docker container |
| `eks/` | own | provider for EKS clusters, through the AWS SDK |
| `addons/chaosmesh/` | own | the Chaos Mesh add-on, from its vendored chart, registered as `chaosmesh` |
| `plugins/<name>/` | own, one each | the plugin binaries `k3s`, `vcluster`, `eks` and `chaosmesh`, each a `main` that serves the driver with `plugin/serve` |
| `plugin/` | own | the plugin protocol: the `cluster/provider` and `cluster/addon` families (protocol 1), `RawOptions` checked against the `Schema` a plugin reports, the gRPC definition, `serve` and `dial` |
| `kube/` | own | standalone helpers on client-go alone: `kubeconfig` (a per-environment file store, and explicit export into a named kubeconfig file), `client` (a REST config from kubeconfig bytes), `apply` (server-side apply and label-scoped removal), `wait` (rollouts, namespaces, conditions) and `lock` (a cross-process file lock) |
| `runtime/` | own | brings a resolved stack-spec backend up and down: the provider (compiled in, or a plugin a `Source` finds), a vcluster layered on a named or shared host, and add-ons with their outputs; stack engines (`Options.Engines`, or the plugin `stack/engine/<name>` through stack-spec's `plugin/dial`); `AddTo` registers them all with a backends registry before `Resolve`, engines with the session kinds they run on |

## kube

A `kubeconfig.Store` keeps one self-contained file per environment (mode 0600, directory 0700), by
default under `$XDG_STATE_HOME/<tool>/kubeconfig`, which `DefaultDir` works out from an environment
the caller passes. `Export` merges into a file the caller names, never one it found through
`KUBECONFIG` or the home directory, never changes the current context unless asked, and refuses to
overwrite a cluster or user another context refers to. Every write is atomic under a file lock
beside the file.

## Releases

release-please releases every module from one commit, tagging the sub-modules `<path>/vX.Y.Z`
(`k3s/v0.0.0`) and the main module `vX.Y.Z`. Each sub-module other than `kube` requires the main
module at a tagged release. A library release is the tagged source archive, a signed
`checksums.txt` and provenance; a plugin's release (`plugins/<name>/vX.Y.Z`) is also built and
published as a signed plugin. See [Verifying a release](../../SECURITY.md#verifying-a-release).
