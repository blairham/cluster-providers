# Providers and add-ons

Every provider is a `cluster.Driver`: a name, a typed options value, and `Open(ctx, options,
settings)`. A registry opens one by name and refuses an unknown name or an options value of the
wrong type with the list of what is registered. In a `backends.yaml` the options sit under
`cluster.options` beside the `provider`; the keys below are their YAML names.

## Settings

`cluster.Settings` is what every provider is given besides its own options: the parts of the
process a library may not reach for itself.

| Field | |
|---|---|
| `Owner` | Marks what this caller creates (the `app.kubernetes.io/managed-by` label, or the provider's equivalent), and is what `Delete` checks. Required: a provider refuses to open without it. |
| `StateDir` | A directory the provider may keep files in, such as a kubeconfig it writes. Empty means it keeps none and refuses what needs one. |
| `Env` | The whole environment of any child process the provider starts, as `KEY=value`. Nil means an empty environment; the process's own is never inherited. |

## The rules

- **Reading never creates.** `Lookup` and `Describe` never create a cluster, a namespace or a
  secret.
- **Never touch what it did not create.** Ownership is by label; `Delete` removes only what
  carries it. The current kube context is never changed.
- **Typed errors and typed capabilities**, never parsed stderr and never CLI advice.
- **TLS is always verified.** Skip-verify is never a fallback.

Two exceptions are forced by third-party code:

- **`kind`** uses the embedding program's environment: its container-runtime commands inherit it
  through a package-level runner, and it reads its own `KIND_EXPERIMENTAL_*_NETWORK` and proxy
  variables (kubeconfig paths are always explicit). Its create cannot be interrupted midway: a
  canceled `Ensure` returns at once, and the half-made cluster is already marked as owned, so
  `Delete` removes it.
- **A kubeconfig's exec credential plugin** is run by client-go with the embedding program's
  environment plus the entry's own env. Refusing such kubeconfigs would make `existing` unusable
  with most hosted clusters; `kube/client` makes the same exception.

## Providers

### `existing`

A cluster that already exists: one context of a kubeconfig the caller names. It never reads
`$KUBECONFIG` or a default location, never changes the file, and never changes its current context.
Its sessions hand out a self-contained kubeconfig holding that one context alone. It creates and
owns nothing: `Ensure` returns a context that exists, and `Delete` refuses every cluster.

| Option | |
|---|---|
| `kubeconfig` | The absolute path of the kubeconfig file. Required. |
| `context` | The context used when a `cluster.Ref` names none. Empty means the file's current context. |

### `kind`

Local clusters through the kind Go library. Its sessions offer `NodeAccess`, naming the node
containers.

| Option | |
|---|---|
| `nodeImage` | The kind node image. |
| `runtime` | The container runtime: `docker` or `podman`. |
| `workers` | Worker nodes beside the control plane. |
| `mounts` | Host directories every node mounts: `hostPath` (absolute), `containerPath` (empty means the host path), `readOnly`. |
| `registry` | Run a local image registry beside a cluster this provider creates (below). Default `false`. |

With `registry: true`, creating a cluster also runs a `registry:2` container named
`<cluster>-registry`, published on a free port of `127.0.0.1` and connected to the `kind` network,
following kind's local registry recipe:

- the cluster is created with containerd's `config_path` set to `/etc/containerd/certs.d`, and every
  node gets `/etc/containerd/certs.d/localhost:<port>/hosts.toml` sending `localhost:<port>` to the
  registry container, so an image pushed to `localhost:<port>/web:1` from this machine is pulled by
  that same name in a pod;
- the KEP-1755 ConfigMap `kube-public/local-registry-hosting` names it (`localRegistryHosting.v1`,
  with `host: localhost:<port>`), which is how tools in and around the cluster find it;
- the cluster's `Capabilities.Registry` is `{Push: "localhost:<port>", Pull: "localhost:<port>"}`,
  read from that ConfigMap, so `Lookup`, `Open` and `Describe` report it whatever the option says.

The container carries the labels `io.github.blairham.cluster-providers.kind.cluster` and
`io.github.blairham.cluster-providers.kind.owner`, which are its ownership: `Delete` removes it with
the cluster only when both name that cluster and this caller, and never touches a container it did
not make. `Ensure` again reuses the registry and its port, starting it if it stopped. A cluster
that already exists without a registry this caller made for it is refused with a
`*kind.RegistryError` (matching `kind.ErrRegistry`) before anything changes, adoption included:
its nodes were not made for one, and retrofitting them is not attempted. Delete and re-create it
with `registry: true`.

### `docker`

A Docker daemon, whose sessions are stack-spec docker sessions (`engine.SessionDocker`) for an
engine that runs containers through the Docker API. It attaches and owns nothing: the one cluster is
the daemon, `Ensure` never creates one, and `Delete` refuses it. Every read pings the daemon.

| Option | |
|---|---|
| `host` | The Docker API endpoint, `unix:///path` or `tcp://host:port`. Empty means the first of the endpoint sources below. |
| `name` | The daemon's cluster name. Empty means `default`. |
| `tls` | `ca`, `cert` and `key`, absolute paths to PEM files. Empty means the context's TLS material, or `ca.pem`, `cert.pem` and `key.pem` in `DOCKER_CERT_PATH` when `Settings.Env` sets `DOCKER_TLS_VERIFY`. |

With no `host`, the endpoint is the first of these, every variable read from `Settings.Env`, never
the process's own environment:

1. `DOCKER_HOST`, with TLS from `DOCKER_TLS_VERIFY` and `DOCKER_CERT_PATH`;
2. the Docker context `DOCKER_CONTEXT` names;
3. the Docker context `currentContext` names in `$DOCKER_CONFIG/config.json`
   (`$HOME/.docker/config.json` when `DOCKER_CONFIG` is unset);
4. `unix:///var/run/docker.sock`.

A context resolves through Docker's context store: the `docker` endpoint's `Host` in
`contexts/meta/<sha256 of the name>/meta.json`, with `ca.pem`, `cert.pem` and `key.pem` from
`contexts/tls/<sha256 of the name>/docker/` when they are there. So a machine whose daemon runs
behind a context (a desktop VM, for one) needs no `DOCKER_HOST`. The context `default` means the
local socket. A named context that does not exist is an error naming it, never a fallback, and so is
a context that skips TLS verification. Docker's config and context store are only read, never
written.

ssh and npipe endpoints are refused, and so is an endpoint on another machine without TLS.

### `k3s` (module `k3s`)

One k3s server in one docker container, made through the docker Engine API.

| Option | |
|---|---|
| `image` | The k3s server image. |
| `dockerHost` | The docker endpoint (`unix://` or `tcp://`). |
| `tlsDir` | A directory with the endpoint's `ca.pem`, `cert.pem` and `key.pem`. |
| `disable` | Packaged k3s components to leave out. |

It has no local registry option: its clusters report no `Capabilities.Registry`. Point an engine at
a registry through the engine's own `registry` option instead, one the k3s node can pull from.

### `eks` (module `eks`)

EKS clusters through the AWS SDK. It attaches by default; with `create: true` it creates a missing
cluster, its managed node groups and the Pod Identity agent, all tagged with the owner, and
`Delete` removes only a cluster with that tag. `Planner` reports what `Ensure` would create. Grants
are Pod Identity associations. It never loads AWS configuration itself: the caller passes an
`aws.Config` (`eks.New`), or the program registering the driver passes a `LoadConfig`
(`eks.Driver`). Its sessions mint a new kubeconfig per `Kubeconfig` call, since a token lasts
minutes.

| Option | |
|---|---|
| `region` | The AWS region. |
| `profile` | The AWS profile. |
| `create` | Create a missing cluster. |
| `version` | The Kubernetes version of a created cluster. |
| `roleARN` | The IAM role of a created cluster's control plane. |
| `subnets`, `securityGroups` | Of a created cluster. |
| `nodeGroups` | The managed node groups of a created cluster. |
| `podIdentity` | Install the Pod Identity agent on a created cluster. |

### `vcluster` (module `vcluster`)

A virtual cluster layered on any other provider's cluster: a `cluster.LayeredDriver`, opened on a
host with `Registry.OpenOn`, and configured by a backend's `vcluster:`.

| Option | |
|---|---|
| `exposure` | How the virtual cluster is reached: `type` `port-forward` (the default), `load-balancer`, `slot` (a slot of a pool, with `slot:` options for its per-slot address and node port) or `node-port` (below). |
| `values` | Chart values merged over its own; an owned virtual cluster is applied again when they change. |
| `namespacePrefix` | The prefix of the host namespace it lives in, before its name. Empty means `vcluster-`. |
| `namespace` | The exact host namespace it lives in, whatever its name, in place of `namespacePrefix` (setting both is an error). Use it to adopt a virtual cluster that already runs in a known namespace: `Ensure` with `Adopt` labels it as owned and applies it with these options; without `Adopt` it is refused, and `Delete` refuses it until it is owned. |
| `timeout` | How long to wait for it. |

The `node-port` exposure is for a caller that fronts a fixed node port on the host with an address
of its own, such as a proxy on its loopback. `exposure.nodePort` (required, 30000 to 32767) is the
node port of the API server's Service, which becomes a NodePort Service on it, and
`exposure.address` (required, `host:port`) is where the caller reaches that node port. The API
server's certificate carries the address's host as an extra SAN, and sessions dial
`https://<address>`, verified against the virtual cluster's CA. Opening a session checks that the
Service serves that node port. It claims nothing, so deleting frees nothing more.

```yaml
backends:
  local:
    cluster: {provider: kind}
    engine: web
    vcluster:
      namespace: team-a
      exposure:
        type: node-port
        nodePort: 30443
        address: "127.0.0.1:41234"
```

## Add-ons

Add-ons install on any provider's cluster. Each is an `addon.Driver`, opened by name from options
like a provider, and `addon.Registry.AddTo` registers them with a backends registry so a backend's
`addons:` can choose them. They are cloud-neutral.

| Add-on | Options |
|---|---|
| `prometheus` | `namespace`, `scrapeInterval`, `timeout`, `relay` |
| `standins` | `namespace`, `redis`, `kafka`, `timeout`: plain Redis and Kafka at stable in-cluster names |
| `chaosmesh` (module `addons/chaosmesh`) | `namespace`, `socketPath`, `nodes`, `timeout`, `placement`; from its vendored chart |

On a layered cluster (a vcluster), both `prometheus` and `chaosmesh` install on the host, where the
nodes are. Two options change that for a client that sees only the layered cluster:

- `prometheus`'s `relay: true` keeps the server on the host and adds a relay in the layered cluster, a
  Service at the server's namespace, name and port whose pod forwards to the host Service's cluster IP.
  The endpoint then names the relay, which a client of the layered cluster can port-forward to (its API
  can neither proxy nor forward to a host Service). Status is ready once the relay is.
- `chaosmesh`'s `placement: cluster` installs Chaos Mesh in the layered cluster itself, so its
  resources are visible there and select the layered cluster's own pods. The default, `host`, keeps it
  on the host.

On k3s, set `chaosmesh`'s `socketPath` to `/run/k3s/containerd/containerd.sock`: k3s runs its own
containerd there, not at containerd's default path.

## Plugins

`k3s`, `vcluster` and `eks` (`cluster/provider/<name>`) and `chaosmesh` and `prometheus`
(`cluster/addon/<name>`) are also published as plugin binaries, each serving its driver with `plugin/serve`;
`plugin/dial` makes a launched plugin an ordinary driver again. Over the wire a cluster is plain
data, and typed errors, progress events and a layered driver's host cross it. A plugin's release is
tagged `plugins/<name>/vX.Y.Z`, built for linux and darwin (amd64, arm64), published to
`ghcr.io/blairham/cluster/{provider,addon}/<name>` and signed keyless.
