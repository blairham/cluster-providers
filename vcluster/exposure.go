// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster

import (
	"context"
	"errors"
	"fmt"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/slot"
)

// Exposure is how the caller reaches a virtual cluster's API server. It is
// used in two steps, because the API server's certificate must name the
// address before the virtual cluster starts.
type Exposure interface {
	// Name identifies the exposure, such as "port-forward".
	Name() string

	// Prepare runs before the virtual cluster is installed. It claims
	// whatever the address needs and says how the API server's Service is
	// shaped and which names its certificate carries.
	Prepare(ctx context.Context, host cluster.Session, vc Instance) (*Plan, error)

	// Connect returns the address a session dials, once the virtual
	// cluster runs. The session owns the connection and closes it.
	Connect(ctx context.Context, host cluster.Session, vc Instance, p *Plan) (*Connection, error)
}

// Instance names one virtual cluster on its host.
type Instance struct {
	// Name is the virtual cluster's name; Namespace is its host namespace.
	Name, Namespace string
	// Service is the host Service in front of the API server.
	Service string
}

// Plan is what an exposure needs from the install.
type Plan struct {
	// Release gives back whatever Prepare claimed. Nil means nothing.
	Release func(ctx context.Context) error
	// ServiceType is the API server Service's type: "ClusterIP",
	// "NodePort" or "LoadBalancer".
	ServiceType string
	// SANs are extra names and addresses the certificate must carry.
	SANs []string
	// NodePort is the node port to use for a "NodePort" Service; zero lets
	// the host choose.
	NodePort int
}

// Connection is a reachable API server.
type Connection struct {
	// Close ends the connection, such as a port-forward. Nil means
	// nothing to close.
	Close func() error
	// Server is the URL to dial, such as "https://127.0.0.1:52011".
	Server string
	// ServerName is the name TLS verifies the certificate against.
	ServerName string
}

// PortForward returns the default exposure: a port-forward from the
// caller's loopback to the API server pod, owned by the session.
func PortForward() Exposure { return nil }

// LoadBalancer returns an exposure through a Service of type LoadBalancer
// on the host. It needs a host whose capabilities provide load balancers,
// and refuses one that does not.
func LoadBalancer() Exposure { return nil }

// Slot returns an exposure through one slot of a pool of addresses made
// ahead of time: it claims a slot with p and reaches the API server at
// address(slot), a URL the pool's owner has already routed to the host
// node port nodePort(slot).
func Slot(_ slot.Pool, _ func(slot int) string, _ func(slot int) int) Exposure {
	return nil
}

func unimplemented(what string) error {
	return fmt.Errorf("vcluster: %s: %w", what, errors.ErrUnsupported)
}
