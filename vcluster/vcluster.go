// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package vcluster is the layered provider: a virtual cluster inside a
// namespace of any other provider's cluster. Its sessions report the host's
// session and a name map from virtual objects to the host objects that run
// them, and its grants are the host's, made for the host's twin of the
// workload's ServiceAccount.
//
// The upstream chart is vendored, pinned and rendered locally; only the
// overrides are this package's. Every object it creates on the host carries
// [cluster.OwnerLabel], and Delete removes the namespace only when it does.
//
// The API server is reached through an [Exposure]: a port-forward by
// default, the host's own LoadBalancer, or a slot from a pool. Whichever it
// is, TLS is verified against the virtual cluster's own CA, read from the
// host; skip-verify is never a fallback.
//
// It is its own Go module, because rendering the chart needs the Helm SDK.
package vcluster

import (
	"github.com/blairham/cluster-providers/cluster"
)

// Name returns the provider's name: "vcluster".
func Name() string { return "vcluster" }

// Options configure the virtual clusters the provider makes.
type Options struct {
	// Exposure reaches the API server. Nil means [PortForward].
	Exposure Exposure
	// NamespacePrefix prefixes the host namespace of each virtual cluster,
	// "<prefix><name>". Empty means "vcluster-".
	NamespacePrefix string
}

// New returns a provider that makes virtual clusters on clusters of host.
// A [cluster.Ref] names the virtual cluster; hostRef names its host. The
// host provider is used read-only, except to grant roles: New never
// creates the host cluster.
func New(_ cluster.Provider, _ cluster.Ref, _ Options) (cluster.Provider, error) {
	return nil, unimplemented("New")
}
