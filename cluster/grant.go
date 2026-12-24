// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import "context"

// Grant gives one ServiceAccount one cloud role.
type Grant struct {
	// Namespace and ServiceAccount name the workload's ServiceAccount, in
	// the cluster the grant is made for. A layered provider maps them to
	// the host's ([NameMap]) and grants there.
	Namespace, ServiceAccount string
	// Role is the cloud role, as the provider names roles.
	Role string
}

// NoGrants is embedded by a provider whose clusters cannot give workloads a
// cloud identity: each method returns a [*UnsupportedError].
type NoGrants struct {
	// Provider is the provider's name, for the error.
	Provider string
}

// Grant returns a [*UnsupportedError].
func (n NoGrants) Grant(context.Context, Ref, Grant) error {
	return &UnsupportedError{Provider: n.Provider, Op: "granting a workload identity"}
}

// Revoke returns a [*UnsupportedError].
func (n NoGrants) Revoke(context.Context, Ref, Grant) error {
	return &UnsupportedError{Provider: n.Provider, Op: "revoking a workload identity"}
}

// Grants returns a [*UnsupportedError].
func (n NoGrants) Grants(context.Context, Ref) ([]Grant, error) {
	return nil, &UnsupportedError{Provider: n.Provider, Op: "listing workload identities"}
}
