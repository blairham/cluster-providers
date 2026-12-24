// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"fmt"

	"github.com/blairham/stack-spec/engine"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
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
//
// The API server's warnings are dropped rather than written to standard
// error, since the library never writes to the process's streams; a caller
// that wants them sets its own WarningHandler on the result.
//
// A kubeconfig that names a credential plugin (an exec entry) is accepted:
// the plugin is the user's own choice of program, and client-go runs it with
// the embedding program's environment plus the entry's env. That is the one
// child process this module does not start with an explicit environment.
func RESTConfig(ctx context.Context, s Session) (*rest.Config, error) {
	kc, err := s.Kubeconfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("cluster: the session's kubeconfig: %w", err)
	}
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kc)
	if err != nil {
		return nil, fmt.Errorf("cluster: the session's kubeconfig: %w", err)
	}
	if cfg.Insecure {
		return nil, &InsecureError{Provider: s.Cluster().Provider}
	}
	cfg.WarningHandler = rest.NoWarnings{}
	return cfg, nil
}
