// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import "context"

// NodeAccess is implemented by a [Session] whose cluster's nodes are
// containers a container runtime on this machine runs, such as a kind
// cluster's. It is optional: a consumer asks for it with a type assertion,
// and a cluster without it is reached only through its API server.
//
// It is for what the API cannot do on a local cluster: loading an image
// into the nodes without a registry, reading a node's filesystem, or
// running a container beside the nodes on their network. A consumer runs
// the named runtime's own commands against the named containers; the
// provider starts nothing for it.
type NodeAccess interface {
	// Nodes reports the cluster's node containers. It is read-only.
	Nodes(ctx context.Context) (*Nodes, error)
}

// Nodes are a cluster's node containers.
type Nodes struct {
	// Runtime is the container runtime that runs them, as its command is
	// named: "docker" or "podman".
	Runtime string
	// Network is the runtime network the nodes are attached to, so a
	// container started on it reaches them by name.
	Network string
	// Names are the node containers' names, the control plane first, then
	// the workers sorted.
	Names []string
}
