// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"

	"github.com/blairham/stack-spec/engine"
	"k8s.io/client-go/rest"
)

// Session is a connection to one cluster. It satisfies stack-spec's
// engine.Session, so it can be handed to any engine. The caller that opened
// it closes it.
type Session interface {
	engine.Session

	// Capabilities are what the cluster offers.
	Capabilities() Capabilities

	// Host returns the session to the host cluster when this one is
	// layered on it, such as a virtual cluster, and false otherwise. The
	// host session is owned by this one: closing this closes it.
	Host() (Session, bool)

	// Names maps this cluster's objects to the host objects that stand for
	// them. It is nil when the cluster is not layered.
	Names() NameMap

	// Close releases everything the session holds, such as a port-forward.
	// It is safe to call more than once.
	Close() error
}

// NameMap maps an object in a layered cluster to the host object that
// stands for it, such as the host pod a virtual cluster's pod runs as.
type NameMap interface {
	// HostObject returns the host object for obj, and false when obj has
	// none (it exists only in the layered cluster).
	HostObject(obj Object) (Object, bool)
}

// Object names a Kubernetes object by resource.
type Object struct {
	// Group is empty for the core group.
	Group, Resource string
	// Namespace is empty for a cluster-scoped object.
	Namespace, Name string
}

// RESTConfig returns a client configuration for the session's cluster, from
// the kubeconfig the session hands out. Nothing else is read: no file,
// environment variable or default location. The API server's certificate is
// verified; a kubeconfig that asks to skip verification is refused with a
// [*InsecureError].
func RESTConfig(_ context.Context, _ Session) (*rest.Config, error) {
	return nil, unimplemented("RESTConfig")
}
