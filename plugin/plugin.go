// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package plugin is the wire contract of cluster provider and add-on
// plugins: their protocol families, as a host registers them with
// plugin-registry, and the options a plugin's driver takes, as data checked
// against the schema the plugin reports.
//
// A provider or add-on is written once, against cluster.Driver or
// addon.Driver, and runs either in the caller's process or as a plugin
// binary. Package serve wraps a driver as a plugin binary; package dial
// makes a launched plugin an ordinary driver again, so a caller registers it
// in a cluster.Registry or addon.Registry like any other.
//
// The protocol is gRPC (package pluginv1, generated from
// proto/cluster/plugin/v1/plugin.proto). Over the wire a cluster is plain
// data: its name, ID, capabilities and kubeconfig, which the plugin mints
// for each use, and the host session of a layered one. Long operations
// stream progress ([cluster.Event]). A failed call carries its typed error,
// so errors.Is and errors.As work as they do in process. A layered driver
// reaches its host provider, and an add-on its session, through a
// connection the caller serves back on the plugin's broker.
//
// The plugin runs on the caller's machine, so a session's node access (a
// local cluster's node containers) holds across the wire.
package plugin

import "github.com/blairham/plugin-registry/family"

// ProtocolVersion is the version of both families' protocol. Within a
// version messages only gain fields; a breaking change is a new version, and
// hosts keep speaking the previous one for at least a minor release.
const ProtocolVersion = 1

// The keys a plugin is dispensed under.
const (
	ProviderDispense = "provider"
	AddonDispense    = "addon"
)

// ProviderFamily is the cluster provider family: plugins published at
// cluster/provider/<name>, speaking [ProtocolVersion].
func ProviderFamily() family.Family {
	return family.Family{
		Name:      "cluster-provider",
		Type:      "cluster/provider",
		Protocols: []int{ProtocolVersion},
		Cookie:    family.Cookie{Key: "CLUSTER_PROVIDER_PLUGIN", Value: "cluster-provider"},
	}
}

// AddonFamily is the add-on family: plugins published at
// cluster/addon/<name>, speaking [ProtocolVersion].
func AddonFamily() family.Family {
	return family.Family{
		Name:      "cluster-addon",
		Type:      "cluster/addon",
		Protocols: []int{ProtocolVersion},
		Cookie:    family.Cookie{Key: "CLUSTER_ADDON_PLUGIN", Value: "cluster-addon"},
	}
}
