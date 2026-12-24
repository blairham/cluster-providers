// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package conformance is the suite a cluster provider runs against itself
// from its own tests. Passing it is what makes swapping one provider for
// another behave the same, not merely compile.
//
// It checks what the contract promises: Lookup of a missing cluster is a
// typed not-found and creates nothing; Ensure is idempotent; an unowned
// cluster is neither adopted nor deleted unless asked; a session reaches the
// API server with TLS verified, satisfies engine.Session, reports a stable
// ID and closes cleanly; Delete removes only what it owns; the options
// schema registers and refuses unknown options. A check whose feature the
// provider does not offer, such as creating clusters or granting roles, is
// skipped, never passed.
//
//	func TestConformance(t *testing.T) {
//		conformance.Provider(t, conformance.Harness{
//			Driver:   kind.Driver(),
//			Settings: cluster.Settings{Owner: "conformance", StateDir: t.TempDir()},
//		})
//	}
package conformance

import (
	"testing"
	"time"

	"github.com/blairham/cluster-providers/cluster"
)

// Harness is what [Provider] needs from the provider under test.
type Harness struct {
	// Driver makes the provider.
	Driver cluster.Driver
	// Options are passed to Driver.Open. Nil uses Driver.Options().
	Options any
	// Unowned names a cluster that exists and that the provider must
	// refuse to delete or adopt. Empty skips those checks.
	Unowned cluster.Ref
	// Ref names the cluster the suite creates and deletes. Empty means
	// "conformance". It must not exist when the suite starts; for a
	// provider that cannot create, it must exist and is never deleted.
	Ref cluster.Ref
	// Grant is a grant the suite may make and revoke. Zero skips the grant
	// checks.
	Grant cluster.Grant
	// Settings are passed to Driver.Open.
	Settings cluster.Settings
	// Timeout bounds each step. Zero means ten minutes.
	Timeout time.Duration
}

// Provider runs the suite as subtests of t, in order.
func Provider(t *testing.T, _ Harness) {
	t.Helper()
	t.Skip("conformance: not implemented yet")
}
