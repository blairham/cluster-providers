// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import "context"

// Provider makes, finds and connects to clusters of one kind. Every method
// is safe for concurrent use, and context is its only way to cancel.
type Provider interface {
	// Name is the name the provider is registered under, such as "kind".
	Name() string

	// Lookup reports the cluster ref names. It is read-only: it creates
	// nothing, even when the cluster is missing, which is a
	// [*NotFoundError].
	Lookup(ctx context.Context, ref Ref) (*Info, error)

	// Ensure makes the cluster exist and returns it. It is idempotent: a
	// cluster this caller owns is returned as it is. A cluster that exists
	// without the caller's owner mark is a [*NotOwnedError] unless
	// req.Adopt is set. A provider that cannot create clusters marks none:
	// it returns a cluster that exists as it is, with an empty Owner, and a
	// [*UnsupportedError] for a missing one.
	Ensure(ctx context.Context, req Request) (*Info, error)

	// Delete removes the cluster, and only when it carries the caller's
	// owner mark; any other is a [*NotOwnedError]. A missing cluster is not
	// an error.
	Delete(ctx context.Context, ref Ref) error

	// Open connects to the cluster. The session owns whatever the
	// connection needs, such as a port-forward, until it is closed.
	Open(ctx context.Context, ref Ref) (Session, error)

	// Describe reports the cluster in more detail than Lookup, for a
	// person to read. It is read-only.
	Describe(ctx context.Context, ref Ref) (*Description, error)

	// Grant gives a workload's ServiceAccount a cloud role, and Revoke
	// takes it back; both are idempotent. Grants lists what is granted. A
	// cluster whose [Capabilities.WorkloadIdentity] is nil returns a
	// [*UnsupportedError] from all three; embed [NoGrants] for that.
	Grant(ctx context.Context, ref Ref, g Grant) error
	Revoke(ctx context.Context, ref Ref, g Grant) error
	Grants(ctx context.Context, ref Ref) ([]Grant, error)
}

// Ref names a cluster within its provider.
type Ref struct {
	// Name is the cluster's name. What it means is the provider's: a kind
	// cluster's name, a kubeconfig context, a virtual cluster's name.
	Name string
}

// Request asks [Provider.Ensure] for a cluster.
type Request struct {
	Ref Ref
	// Adopt lets Ensure take a cluster that exists without the caller's
	// owner mark, and mark it. Without it such a cluster is refused.
	Adopt bool
}

// Info is a cluster as [Provider.Lookup] and [Provider.Ensure] report it.
type Info struct {
	// Host is the host cluster of a layered one; nil otherwise.
	Host *Info
	// Ref and Provider name the cluster.
	Ref      Ref
	Provider string
	// ID is stable for the cluster's lifetime, so a caller can refuse to
	// act on an environment recorded against a different cluster.
	ID string
	// Owner is the owner mark the cluster carries; empty when it carries
	// none.
	Owner        string
	Capabilities Capabilities
	// Created is true when this Ensure call created the cluster.
	Created bool
}

// Description is a cluster in detail, for a person to read.
type Description struct {
	// Server is the API server's URL, as a session reaches it.
	Server string
	// Version is the Kubernetes version the API server reports.
	Version string
	Nodes   []Node
	// Details are provider-specific facts, in the order to show them.
	Details []Detail
	Info    Info
}

// Node is one node of a cluster.
type Node struct {
	Labels map[string]string
	Name   string
	// Roles are the node's roles, such as "control-plane", sorted.
	Roles []string
}

// Detail is one provider-specific fact.
type Detail struct {
	Name, Value string
}
