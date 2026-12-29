# AGENTS.md: cluster-providers

Guidance for AI coding agents working in this repo. `CLAUDE.md` imports it.

## Project overview

One contract for making, finding and connecting to Kubernetes clusters. Providers register
in-process, `database/sql`-driver style, and are chosen at run time by name from a backend or a
flag. Built in: `existing`, `kind`, `docker` (a Docker daemon, whose sessions are docker sessions), `k3s`, `eks` (attaches; creates only when asked) and the layered `vcluster`; add-ons (Chaos Mesh, Prometheus,
service stand-ins) install on any provider's cluster; a conformance suite every provider runs
against itself. Module `github.com/blairham/cluster-providers`, Go 1.27. Sessions satisfy
`github.com/blairham/stack-spec`'s `engine.Session`.

**Pre-release.** Every package in the table below is implemented; the module is `v0` (see Design
decisions).

## Quick reference

| | |
| --- | --- |
| `make build` | `go build` and `go vet` in every module |
| `make test` | `go test -race` in every module (no cluster, no docker) |
| `make fmt` / `make vet` / `make tidy` | gofumpt, `go vet`, `go mod tidy` |

## Project structure

| Path | Module | What it is |
| --- | --- | --- |
| `cluster/` | main | the contract: `Provider`, `Session`, `Capabilities`, grants, typed errors, `Driver` and `Registry`; `LayeredDriver` and `Registry.OpenOn` for a provider opened on a host; `Event`, `WithProgress` and `Report`, the progress of long operations carried in the context; `NodeAccess`, the optional session interface naming a local cluster's node containers; `KindedDriver` and `SessionKindOf`, a driver whose sessions are not Kubernetes ones (stack-spec's `engine.SessionDocker`: `engine.DockerSession`s whose `Kubeconfig` is `engine.ErrNotKubernetes`), which `Registry.AddTo` names in the backends entry so `Resolve` refuses an engine, vcluster layer or add-on that cannot use them |
| `existing/` | main | provider for a kubeconfig context the caller names |
| `docker/` | main | provider for a Docker daemon, a `cluster.KindedDriver` whose sessions are stack-spec docker sessions: attaches only (the one cluster is the daemon, `default` unless `Options.Name` says otherwise; Ensure never creates, Delete refuses it), endpoint from `Options.Host`, else `DOCKER_HOST` in `Settings.Env`, else the Docker context `DOCKER_CONTEXT` names, else the `currentContext` in `$DOCKER_CONFIG/config.json` (default `$HOME/.docker`; read only, through Docker's context store, a missing named context an error), else the local socket, TLS from `Options.TLS`, the context's, or `DOCKER_TLS_VERIFY`/`DOCKER_CERT_PATH` in `Settings.Env`; unix and tcp only (ssh, npipe and plain tcp to another machine refused), on the standard library |
| `kind/` | main | provider for kind clusters, through the kind Go library; `Options.Mounts` are host directories every node mounts, `Options.Ports` publish control-plane node ports on this machine (127.0.0.1 and TCP by default; fixed at creation), `Options.Registry` runs a local image registry beside a created cluster (owned by label, removed with it, published as the KEP-1755 ConfigMap and `Capabilities.Registry`), and its sessions offer `NodeAccess` |
| `slot/` | main | the Lease-per-slot claim primitive |
| `addon/` | main | the add-on interface; `Driver` and `Registry`, opening add-ons by name from options like providers, and `Registry.AddTo`, which registers them with a backends registry; `Outputter`, the optional interface for the values and stand-in services an add-on offers |
| `addons/prometheus/`, `addons/standins/` | main | add-ons with plain manifests, each with a `Driver` |
| `conformance/` | main | the suite every provider runs against itself, by its driver's session kind (a docker session answers the Docker API's ping); `Addon`, the suite every add-on runs |
| `internal/dockerapi/`, `internal/dockertest/` | main | the few Docker Engine API reads this module makes, on the standard library (unix, tcp, tcp with verified TLS; ssh and npipe refused), and a fake daemon for tests |
| `chart/` | own | renders a vendored Helm chart to objects; no releases, no fetching |
| `vcluster/` | own | the layered provider, its `Exposure`, and `Options.Values` (chart values merged over its own; an owned virtual cluster is applied again when they change); `Driver()`, a `cluster.LayeredDriver` whose `DriverOptions` choose the exposure as data (port-forward, load-balancer, a slot of a pool with per-slot address and node port, or a fixed node port the caller fronts at an address of its own) and the host namespace (a prefix, or an exact `namespace` for adopting one that exists), so a backend's `vcluster:` configures it |
| `k3s/` | own | provider for k3s clusters, one server in one docker container, through the docker Engine API |
| `eks/` | own | provider for EKS clusters, through the AWS SDK: attaches by default; `Options.Create` creates a missing cluster, its managed node groups and the Pod Identity agent, all tagged with the owner, and `Delete` removes only a cluster with that tag; `Planner` reports what `Ensure` would create; grants are Pod Identity associations |
| `addons/chaosmesh/` | own | the Chaos Mesh add-on, from its vendored chart; `Driver()`, registered as `chaosmesh` |
| `plugins/<name>/` | own, one each | the plugin binaries: `k3s`, `vcluster` and `eks` (`cluster/provider/<name>`) and `chaosmesh` and `prometheus` (`cluster/addon/<name>`), each a `main` that serves the driver with `plugin/serve`; a test launches its own binary as the plugin and dials it. Tagged `plugins/<name>/vX.Y.Z`, and that is the plugin's version |
| `plugin/` | own | the plugin protocol: the `cluster/provider` and `cluster/addon` families (protocol 1), `RawOptions` checked against the `Schema` a plugin reports, the gRPC definition (`proto/`, generated into `pluginv1/`), `serve` (a driver as a plugin binary), `dial` (a launched plugin as a driver) and `session` (lend a `cluster.Session` on a plugin connection's broker and receive it on the other side, for other plugin protocols that hand a plugin a session) |
| `kube/` | own | standalone helpers on client-go alone: `kubeconfig` (a per-environment file store, and explicit export into a named kubeconfig file), `client` (a REST config from kubeconfig bytes), `apply` (server-side apply and label-scoped removal), `wait` (rollouts, namespaces, conditions) and `lock` (a cross-process file lock) |
| `runtime/` | own | brings a resolved stack-spec backend up and down: the provider (compiled in, or the plugin `cluster/provider/<name>` a `Source` such as plugin-registry's host finds), a vcluster layered on a named or shared host, and add-ons (`cluster/addon/<name>`) with their outputs; stack engines, compiled in (`Options.Engines`) or the plugin `stack/engine/<name>` (stack-spec's `plugin/dial`), through `Runtime.Engine`; `AddTo` registers the providers, the add-ons, the engines (with their session kinds, `engine.SessionsOf`) and the named plugins (by provider name, or by `cluster/provider/...`, `cluster/addon/...` or `stack/engine/...` address) with a backends registry before `Resolve`; `Up` installs the resolved backend's `addons:` (`AddonChoices`) unless the caller passes its own list, and keeps what each add-on's Install returned in `Env.Addons`; it reads each add-on's Status before Install, lists those it installed (not found already there) in `Env.Installed`, and `Down.UninstallInstalled` removes exactly those, last first; `Attach` opens a session to a backend's cluster that must already exist (Lookup, never Ensure, no add-ons), and that `Env`'s `Down` removes nothing. Overrides are stack-spec's `backends.Override`, applied before `Up` |

The modules other than the main one carry what the main one must not: the Helm SDK, (`k3s`) the
docker Engine API client, or (`eks`) the AWS SDK. `kube` is the exception: it does not require the
main module at all, so a tool can use it without the provider contract. Each other sub-module requires the main module at
a tagged release and replaces it with `../` for development in this repository. release-please
releases every module from one commit, tagging the sub-modules `<path>/vX.Y.Z` (`k3s/v0.0.0`), so a
sub-module that uses something new in the main module requires the version that release will tag:
the `require` line names the main module's next version, never one without what it uses. The
root package's `exclude-paths` lists every sub-module, so a change inside one releases only that
module; `modules_test.go` fails when a module is missing from `go.work`, the packages or those paths.

## Design decisions

- **Small public surface.** Every tool that runs on a cluster imports this module. It is `v0`
  (breaking changes allowed) until `kind` and at least one other provider pass its conformance
  suite; from `v1` it only ever gains fields.
- **The library never touches the process.** No environment reads, standard streams, `os.Exit`,
  signals, working directory or `$HOME`. Callers pass paths (a kubeconfig included) and values in.
  A child process gets an explicit `Cmd.Env`. Third-party code that reads the environment is
  called with explicit options. `context.Context` is the only way to cancel.
- **No package-level mutable state.** Defaults are functions, never exported `var`s. Registries
  are values a caller creates, not globals.
- **Reading never creates.** `Lookup` and `Describe` never create a cluster, a namespace or a
  secret.
- **Never touch what it did not create.** Ownership is by label; `Delete` removes only what
  carries it. The current kube context is never changed.
- **Typed errors and typed capabilities**, never parsed stderr and never CLI advice.
- **TLS is always verified.** Skip-verify is never a fallback.
- **`kind` has two documented departures**, forced by the kind library: it uses the embedding
  program's environment (its container-runtime commands inherit it through a package-level runner
  that cannot be given one without changing it for everyone, and it reads its own
  `KIND_EXPERIMENTAL_*_NETWORK` and proxy variables; kubeconfig paths are always explicit), and its create
  cannot be interrupted midway (a canceled `Ensure` returns at once; the half-made cluster is
  already marked as owned, so `Delete` removes it). Both are in the package documentation.
- **A kubeconfig's credential plugin is the other exception.** `cluster.RESTConfig` accepts a
  kubeconfig whose user runs an exec credential plugin, and client-go runs it with the embedding
  program's environment plus the entry's own env. Refusing such kubeconfigs would make `existing`
  unusable with most hosted clusters. `kube/client` makes the same exception for the same reason.
  No other package may depart from the rules.
- **`eks` never loads AWS configuration.** The SDK's loader reads the environment and the home
  directory, so the caller passes an `aws.Config` (`eks.New`), or the program registering the driver
  passes a `LoadConfig` (`eks.Driver`) that may read them; the library itself does not. Its tokens
  are presigned STS requests made in-process, and its sessions mint a new kubeconfig per
  `Kubeconfig` call (`session.WithKubeconfigFunc`), since a token lasts minutes.
- **`kube` writes kubeconfig files only where it is told to.** A `kubeconfig.Store` keeps one
  self-contained file per environment (mode 0600, directory 0700), by default under
  `$XDG_STATE_HOME/<tool>/kubeconfig`, which `DefaultDir` works out from an environment the caller
  passes. `Export` merges into a file the caller names, never one it found through `KUBECONFIG` or
  the home directory, never changes the current context unless asked, and refuses to overwrite a
  cluster or user another context refers to. Every write is atomic (temporary file and rename)
  under a `lock.Lock` flock beside the file, which is not kubectl's own `<file>.lock`.
  `client.FromKubeconfig` shares `cluster.RESTConfig`'s rules, credential plugins included, and
  `kube/apply` is a standalone copy of `internal/apply` that the main module has not moved to yet.
- **Add-ons are cloud-neutral.** The service stand-ins are plain Redis and Kafka at stable
  in-cluster names; mapping them to a cloud's names belongs to a cloud-specific add-on bundle that
  builds on them, not here.
- **One contract, two ways to run it.** A provider or add-on is written once against `cluster.Driver`
  or `addon.Driver`; `plugin/serve` runs it as a plugin binary and `plugin/dial` makes the launched
  plugin an ordinary driver again, on plugin-registry's shared host. Over the wire a cluster is
  plain data (names, ID, capabilities, a kubeconfig minted per use, node access, and the session
  kind, with a docker session's endpoint and TLS material through the `Docker` rpc); the domain values
  travel as the JSON of the Go types, so they gain fields without a protocol change. Typed errors,
  progress events and a layered driver's host (served back on the broker) cross the wire. A
  breaking change is a new protocol version; regenerate `pluginv1` with protoc, protoc-gen-go
  v1.36.11 and protoc-gen-go-grpc v1.6.1 (`protoc -I proto --go_out=. --go_opt=module=github.com/blairham/cluster-providers/plugin --go-grpc_out=. --go-grpc_opt=module=github.com/blairham/cluster-providers/plugin proto/cluster/plugin/v1/plugin.proto`, from `plugin/`).
- **Heavy dependencies stay out of the main module.** A provider that needs the Helm SDK or a
  cloud SDK is its own Go module in this repository.

## Conventions

- Go, gofumpt, golangci-lint v2 via the pre-commit hook (never by hand); SPDX header on every
  `.go` file. American English, no em dashes in prose.
- No names of other tools, organizations or their services in code, comments, tests or history:
  examples use neutral names (`example.dev`, `web`, `api`).
- The baseline's synced files (`.golangci.yml`, `.pre-commit-config.yaml`, `.gitleaks.toml`,
  `.yamllint.yml`, `.editorconfig`, `.github/renovate.json5`, `.github/CODEOWNERS`, the Scorecard and
  CodeQL workflows) are rendered by `blairham/.github`'s `make sync REPO=cluster-providers`; never
  hand-edit them. It is listed in `repos.yml` there, so the weekly drift check covers it.

## CI/CD

- `ci.yml` calls `blairham/.github`'s `go-ci.yml` (Pre-commit, Build and test, Fuzz); its checks
  report as `CI / <job>`.
- `pr-title.yml` requires a Conventional Commit title: it is the changelog entry and the bump.
- Releases are release-please's (`release-please.yml`): merging its release pull request
  tags every module it releases and calls `release.yml` for the main module, which runs
  `go-release.yml`; a sub-module's release is its tag and GitHub release. It is a library, so
  nothing is built: the release is the tagged source archive, a signed `checksums.txt` and
  provenance. The first release is `v0.0.0`.
- A plugin's release, `plugins/<name>/vX.Y.Z`, is published by `publish-plugin.yml` on the
  release's `published` event: built at the tag for linux and darwin (amd64, arm64), published to
  `ghcr.io/blairham/cluster/{provider,addon}/<name>` at `X.Y.Z` and signed keyless by
  plugin-registry's `publish`, then the plugin index is rebuilt. Hosts accept the module tag
  (plugin-registry's `signature.SignedFrom`, v0.6.0 and later). The `Plugin artifacts` CI job
  publishes every plugin the same way to a local layout with a throwaway key, on every change.
- The repository needs the same settings as the other release-please repos: the
  `RELEASE_APP_CLIENT_ID` variable, the `RELEASE_APP_PRIVATE_KEY` secret, private vulnerability
  reporting, and a `main` ruleset requiring the CI, CodeQL and PR title checks.

## Testing

- `go test -race ./...` needs no cluster and no docker, and never touches the real kubeconfig or
  home directory: files a test reads or writes live under `t.TempDir()`, and `t.Setenv` points
  `HOME` and `KUBECONFIG` at it, so a stray read is caught rather than served.
- Real-cluster tests run in CI only; pull requests run on kind and k3s only (both in the runner's
  docker, in the `Real kind cluster` job). `eks` runs against a real EKS cluster in `eks.yml`, on a manual or
  nightly trigger only, once the repository's variables name the cluster and an OIDC role. Its
  create-and-delete run, which spends money, runs only when the `EKS_CREATE` variable is `true`
  and the variables name the roles and subnets; it is off by default.
- New functionality comes with tests in the same pull request; a bug fix with the test that would
  have caught it.
