// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package addon is the interface for software installed onto a cluster any
// provider made, such as a metrics server or a fault injector.
//
// An add-on installs through a [cluster.Session], so it works the same on
// every provider. On a layered cluster it decides which parts belong on the
// host ([cluster.Session.Host]) and which inside. Everything it creates
// carries [cluster.OwnerLabel] with the owner it was made with, and
// Uninstall removes only what does.
package addon

import (
	"context"

	"github.com/blairham/cluster-providers/cluster"
)

// Addon is one installable piece of cluster software.
type Addon interface {
	// Name identifies the add-on, such as "prometheus".
	Name() string

	// Install makes the add-on present and ready, and waits until it is.
	// It is idempotent. An add-on the cluster cannot run, for want of a
	// capability, returns a [*cluster.UnsupportedError] before changing
	// anything.
	Install(ctx context.Context, s cluster.Session) (*Status, error)

	// Status reports the add-on. It is read-only.
	Status(ctx context.Context, s cluster.Session) (*Status, error)

	// Uninstall removes what Install created, and nothing else. A missing
	// add-on is not an error.
	Uninstall(ctx context.Context, s cluster.Session) error
}

// Status is an add-on as found on a cluster.
type Status struct {
	// Version is the installed version; empty when not installed.
	Version string
	// Endpoints are where the add-on is reached from inside the cluster.
	Endpoints []Endpoint
	Installed bool
	Ready     bool
}

// Endpoint is an in-cluster address of an add-on.
type Endpoint struct {
	// Name says what it serves, such as "web".
	Name string
	// Namespace and Service name the Service.
	Namespace, Service string
	Port               int
}
