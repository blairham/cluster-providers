// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaosmesh

import (
	"context"
	"fmt"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
)

// Name returns the name the add-on's driver registers under, the name in
// its plugin address (cluster/addon/chaosmesh) and in a backend's
// `addons:`. The add-on it opens has the same name.
func Name() string { return "chaosmesh" }

// Driver returns the add-on's driver: its options are [Options], read from
// a backend's YAML, and the owner is the settings' owner.
func Driver() addon.Driver { return driver{} }

type driver struct{}

func (driver) Name() string { return Name() }
func (driver) Options() any { return &Options{} }

func (driver) Open(_ context.Context, options any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, ok := options.(*Options)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{fmt.Sprintf("options are %T, want *chaosmesh.Options", options)},
		}
	}
	opts := *o
	opts.Owner = s.Owner
	if err := opts.withDefaults().check(); err != nil {
		return nil, err
	}
	return named{New(opts)}, nil
}

// named is the add-on under its driver's name. [New]'s add-on keeps the
// name it has always had, the chart's release name.
type named struct{ addon.Addon }

func (named) Name() string { return Name() }
