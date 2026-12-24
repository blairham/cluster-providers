// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package chaosmesh is an add-on that installs a pinned Chaos Mesh from its
// vendored chart, rendered locally and applied with [cluster.OwnerLabel]: no
// helm binary and no chart repository at run time. Install is idempotent;
// Uninstall removes only what it applied.
//
// Its chaos daemon runs on the nodes, so on a layered cluster it is installed
// on the host. When the daemon cannot start, Install returns the cause read
// from the pods' events, not a timeout.
//
// It is its own Go module, because rendering the chart needs the Helm SDK.
package chaosmesh

import (
	"github.com/blairham/cluster-providers/addon"
)

// Version returns the pinned Chaos Mesh version.
func Version() string { return "2.8.10" }

// Options configure the install.
type Options struct {
	// Owner marks what the add-on creates ([cluster.OwnerLabel]).
	// Required.
	Owner string
	// SocketPath is the container runtime's socket on the nodes. Empty
	// means containerd's own, "/run/containerd/containerd.sock".
	SocketPath string
	// Nodes limits the chaos daemon to these nodes. Empty means every
	// node.
	Nodes []string
}

// New returns the add-on.
func New(_ Options) addon.Addon { return nil }
