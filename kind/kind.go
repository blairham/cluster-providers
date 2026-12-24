// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kind is the provider for local clusters made with kind, through
// the kind Go library with explicit options: the container runtime is named,
// never detected from the environment, and the kubeconfig is written only
// under [cluster.Settings.StateDir], never merged into the caller's.
//
// Ownership is recorded before a cluster is created, so a creation that
// fails halfway still leaves a cluster [cluster.Provider.Delete] can remove.
//
// Two departures from this module's rules, both forced by the kind library
// and confined to this package:
//
//   - The container runtime's commands inherit the environment of the
//     program that embeds this package. The kind library runs them through
//     a package-level command runner with no environment setting, and
//     replacing that runner would change it for every user of the library
//     in the program. [cluster.Settings.Env] is therefore not applied to
//     them; this is how DOCKER_HOST and the like reach the runtime.
//   - Creating a cluster cannot be interrupted midway, because the kind
//     library's create takes no context. A canceled context makes Ensure
//     return at once with the context's error; the cluster it was making is
//     already marked as owned, so Delete removes it.
package kind

import (
	"context"
	"errors"
	"fmt"

	"github.com/blairham/cluster-providers/cluster"
)

// Name returns the provider's registered name: "kind".
func Name() string { return "kind" }

// Options configure the clusters the provider makes.
type Options struct {
	// NodeImage is the node image; empty means the kind library's pinned
	// default.
	NodeImage string `yaml:"nodeImage" long:"node-image" value-name:"IMAGE" description:"kind node image"`
	// Runtime is the container runtime: "docker" (the default) or
	// "podman".
	Runtime string `yaml:"runtime" long:"runtime" value-name:"NAME" description:"container runtime: docker or podman"`
	// Workers is how many worker nodes beside the control plane.
	Workers int `yaml:"workers" long:"workers" value-name:"N" description:"worker nodes beside the control plane"`
	// Registry runs a local registry beside the cluster and reports it in
	// the cluster's capabilities.
	Registry bool `yaml:"registry" long:"registry" description:"run a local image registry beside the cluster"`
	// Ingress installs an ingress controller and reports its class.
	Ingress bool `yaml:"ingress" long:"ingress" description:"install an ingress controller"`
}

// Driver returns the driver that registers the provider.
func Driver() cluster.Driver { return driver{} }

type driver struct{}

func (driver) Name() string { return Name() }
func (driver) Options() any { return &Options{} }

func (driver) Open(context.Context, any, cluster.Settings) (cluster.Provider, error) {
	return nil, fmt.Errorf("kind: %w", errors.ErrUnsupported)
}
