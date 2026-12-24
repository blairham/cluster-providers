// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package standins is an add-on that runs local stand-ins for the backing
// services a workload expects to find outside the cluster: a Redis and a
// Kafka, each in-cluster, at a stable Service name, with optional TLS from
// the add-on's own CA and optional authentication.
//
// Its [Endpoints] are what a client needs to connect exactly as a workload in
// the cluster does: address, TLS settings and the CA, and credentials as
// Secret references, never values.
//
// The stand-ins are cloud-neutral by design. Giving them the names a cloud
// service would have is the job of a cloud-specific add-on bundle that
// builds on this one, never of this package.
package standins

import (
	"context"
	"errors"
	"fmt"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
)

// Options say which stand-ins to run.
type Options struct {
	// Owner marks what the add-on creates ([cluster.OwnerLabel]).
	// Required.
	Owner string
	// Namespace holds the stand-ins. Empty means "standins".
	Namespace string
	Redis     []Redis
	Kafka     []Kafka
}

// Redis is one Redis stand-in.
type Redis struct {
	// Name is its Service's name.
	Name string
	// TLS serves TLS only, with a certificate from the add-on's CA.
	TLS bool
	// Auth requires a password, kept in a Secret the add-on creates.
	Auth bool
}

// Kafka is one single-broker Kafka stand-in.
type Kafka struct {
	// Name is its Service's name.
	Name string
	// TLS serves TLS only, with a certificate from the add-on's CA.
	TLS bool
	// SCRAM requires SASL/SCRAM-SHA-512, with users kept in a Secret.
	SCRAM bool
}

// New returns the add-on.
func New(_ Options) addon.Addon { return nil }

// Endpoint is how to reach one stand-in.
type Endpoint struct {
	// Name is the stand-in's name; Kind is "redis" or "kafka".
	Name, Kind string
	// Address is host:port inside the cluster.
	Address string
	// CASecret names the Secret holding the CA, when TLS is on.
	CASecret string
	// AuthSecret names the Secret holding credentials, when they are
	// required.
	AuthSecret string
	TLS        bool
}

// Endpoints reads the installed stand-ins' endpoints. It is read-only.
func Endpoints(_ context.Context, _ cluster.Session, _ Options) ([]Endpoint, error) {
	return nil, fmt.Errorf("standins: %w", errors.ErrUnsupported)
}
