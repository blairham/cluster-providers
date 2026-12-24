// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package existing is the provider for a cluster that already exists: one
// context of a kubeconfig the caller names. It never reads $KUBECONFIG or a
// default location, never changes the file it reads, and never changes its
// current context. Its sessions hand out a kubeconfig holding that one
// context alone.
//
// It creates nothing: [cluster.Provider.Ensure] returns the cluster when
// the context exists and a [*cluster.UnsupportedError] when it does not.
// Delete is unsupported, since nothing it reaches was made by it.
package existing

import (
	"context"
	"errors"
	"fmt"

	"github.com/blairham/cluster-providers/cluster"
)

// Name returns the provider's registered name: "existing".
func Name() string { return "existing" }

// Options choose the kubeconfig. A [cluster.Ref]'s Name is the context;
// empty means the file's current context.
type Options struct {
	// Kubeconfig is the path of the kubeconfig file. Required.
	Kubeconfig string `yaml:"kubeconfig" long:"kubeconfig" value-name:"PATH" description:"kubeconfig file of the existing cluster"`
}

// Driver returns the driver that registers the provider.
func Driver() cluster.Driver { return driver{} }

type driver struct{}

func (driver) Name() string { return Name() }
func (driver) Options() any { return &Options{} }

func (driver) Open(context.Context, any, cluster.Settings) (cluster.Provider, error) {
	return nil, fmt.Errorf("existing: %w", errors.ErrUnsupported)
}
