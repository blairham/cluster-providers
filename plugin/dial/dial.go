// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package dial is the host's half of the plugin protocol: it launches a
// provider or add-on plugin with plugin-registry's shared host and returns
// its driver as an ordinary cluster.Driver or addon.Driver, to register in a
// cluster.Registry or addon.Registry beside the compiled-in ones.
//
//	m := launch.New(launch.Options{Host: "example"})
//	defer m.Close()
//	d, err := dial.Provider(ctx, m, launch.Spec{Path: path, Name: "cluster/provider/k3s"})
//	err = reg.Register(d)
//
// The driver's options are [plugin.RawOptions], checked against the schema
// the plugin reports, so stack-spec's backends package decodes a backend's
// options for it without knowing their Go type. A layered plugin's driver is
// a cluster.LayeredDriver; the host provider stays in the caller's process
// and is served back to the plugin.
//
// The plugin runs until the manager is closed or the plugin is killed.
package dial

import (
	"context"

	"github.com/blairham/plugin-registry/launch"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin"
	"github.com/blairham/cluster-providers/plugin/internal/rpc"
)

// Provider launches s as a cluster/provider plugin and returns its driver.
// s needs Path (and should have Name, for errors); its family, dispense key
// and adapter are this package's.
func Provider(ctx context.Context, m *launch.Manager, s launch.Spec) (cluster.Driver, error) {
	s.Family, s.Dispense, s.Plugin, s.Versioned = plugin.ProviderFamily(), plugin.ProviderDispense, &rpc.ProviderPlugin{}, nil
	c, p, err := launched(ctx, m, s)
	if err != nil {
		return nil, err
	}
	d, err := rpc.NewProviderDriver(ctx, c)
	if err != nil {
		p.Kill()
		return nil, err
	}
	return d, nil
}

// Addon launches s as a cluster/addon plugin and returns its driver, as
// [Provider] does.
func Addon(ctx context.Context, m *launch.Manager, s launch.Spec) (addon.Driver, error) {
	s.Family, s.Dispense, s.Plugin, s.Versioned = plugin.AddonFamily(), plugin.AddonDispense, &rpc.AddonPlugin{}, nil
	c, p, err := launched(ctx, m, s)
	if err != nil {
		return nil, err
	}
	d, err := rpc.NewAddonDriver(ctx, c)
	if err != nil {
		p.Kill()
		return nil, err
	}
	return d, nil
}

func launched(ctx context.Context, m *launch.Manager, s launch.Spec) (*rpc.Conn, *launch.Plugin, error) {
	p, err := m.Launch(ctx, s)
	if err != nil {
		return nil, nil, err
	}
	c, err := launch.As[*rpc.Conn](p)
	if err != nil {
		p.Kill()
		return nil, nil, err
	}
	return c, p, nil
}
