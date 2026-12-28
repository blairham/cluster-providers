# Getting started

One small Go program that does what every tool on this module does: build a registry of the
providers it ships, open one by name, find a cluster, and open a session to it. It uses the
`docker` provider, which attaches to a Docker daemon you already run and never creates or deletes
anything, so it needs no Kubernetes cluster and leaves nothing behind.

## Prerequisites

- Go 1.27
- A running Docker daemon

## 1. A module

```sh
mkdir quickstart && cd quickstart
go mod init example.dev/quickstart
go get github.com/blairham/cluster-providers@latest
```

## 2. The program

Save this as `main.go`:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/docker"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/kind"
)

func main() {
	ctx := context.Background()

	reg := cluster.NewRegistry()
	for _, d := range []cluster.Driver{existing.Driver(), kind.Driver(), docker.Driver()} {
		if err := reg.Register(d); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Println("providers:", reg.Names())

	// An unknown name is refused with the list of what is registered.
	_, err := reg.Open(ctx, "minikube", nil, cluster.Settings{Owner: "quickstart"})
	fmt.Println("open minikube:", err)

	// The docker provider attaches to a daemon; it never creates one. The
	// library never reads the process environment: Settings.Env is the
	// whole of what it sees.
	settings := cluster.Settings{
		Owner: "quickstart",
		Env:   []string{"DOCKER_HOST=" + os.Getenv("QUICKSTART_DOCKER_HOST")},
	}
	p, err := reg.Open(ctx, docker.Name(), &docker.Options{}, settings)
	if err != nil {
		log.Fatal(err)
	}
	ref := cluster.Ref{Name: docker.DefaultName()}
	info, err := p.Lookup(ctx, ref)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("lookup: provider %s, cluster %s, owner %q\n", info.Provider, info.Ref.Name, info.Owner)

	desc, err := p.Describe(ctx, ref)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("describe: server", desc.Server)
	for _, d := range desc.Details {
		fmt.Printf("  %s: %s\n", d.Name, d.Value)
	}

	sess, err := p.Open(ctx, ref)
	if err != nil {
		log.Fatal(err)
	}
	defer sess.Close()
	fmt.Println("session kind:", engine.KindOf(sess))
	if ds, ok := sess.(engine.DockerSession); ok {
		ep, err := ds.Docker(ctx)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("docker endpoint:", ep.Host)
	}

	// Reading never creates, and it never deletes what it did not create.
	_, err = p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: "other"}})
	fmt.Println("ensure other:", err)
	fmt.Println("delete default:", p.Delete(ctx, ref))
}
```

## 3. Run it

Point `QUICKSTART_DOCKER_HOST` at your daemon's socket; `docker context inspect --format
'{{.Endpoints.docker.Host}}'` prints it.

```sh
go mod tidy
export QUICKSTART_DOCKER_HOST=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
go run .
```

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

Your socket path, API version and platform will differ.

What to notice:

- **Providers are chosen by name**, and an unknown name lists what is registered.
- **The provider sees only what it is given**: the endpoint came from `Settings.Env`, not from the
  process environment.
- **The session is a stack-spec session**, here a docker one, so an engine such as
  [compose-rigging](https://github.com/blairham/compose-rigging) can run a stack on it. A
  Kubernetes provider's session hands out a kubeconfig instead.
- **The refusals are typed errors**: `Ensure` of a daemon that is not there is unsupported rather
  than created, and `Delete` of something without the caller's owner mark is refused.

## Next

- Swap in `existing` with `&existing.Options{Kubeconfig: "/abs/path/to/kubeconfig"}` to attach to
  a Kubernetes cluster you already have, or `kind` to make one with `Ensure`.
- [Providers and add-ons](reference/providers.md): every option, and the rules.
- [Packages and modules](reference/modules.md): what lives where.
