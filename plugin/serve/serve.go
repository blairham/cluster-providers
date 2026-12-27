// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package serve is a plugin binary's half of the plugin protocol: it serves
// a cluster provider's or an add-on's driver to the host that launched the
// binary. A plugin's main is one line:
//
//	func main() { serve.Provider(kind.Driver()) }
//
// The driver is the same one a program registers in process; nothing about
// it changes to run as a plugin.
package serve

import (
	"github.com/blairham/plugin-registry/launch"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin"
	"github.com/blairham/cluster-providers/plugin/internal/rpc"
)

// Provider serves d as a cluster/provider plugin and returns when the host
// is done with it. A [cluster.LayeredDriver] is served as one: its host
// provider is the caller's, reached back across the connection.
func Provider(d cluster.Driver) {
	launch.Serve(
		plugin.ProviderFamily(),
		plugin.ProtocolVersion,
		plugin.ProviderDispense,
		&rpc.ProviderPlugin{Driver: d},
		nil,
	)
}

// Addon serves d as a cluster/addon plugin and returns when the host is
// done with it.
func Addon(d addon.Driver) {
	launch.Serve(plugin.AddonFamily(), plugin.ProtocolVersion, plugin.AddonDispense, &rpc.AddonPlugin{Driver: d}, nil)
}

// Launched reports whether this process was launched as a provider or an
// add-on plugin, for a binary that is also a command line.
func Launched() bool {
	return launch.Launched(plugin.ProviderFamily()) || launch.Launched(plugin.AddonFamily())
}
