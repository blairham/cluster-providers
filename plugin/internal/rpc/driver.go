// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/blairham/stack-spec/engine"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin"
	"github.com/blairham/cluster-providers/plugin/pluginv1"
)

// Conn is what a launched plugin dispenses: its connection and broker.
type Conn struct {
	Conn   *grpc.ClientConn
	Broker *goplugin.GRPCBroker
}

// ProviderPlugin adapts a cluster driver to go-plugin, on both sides: the
// plugin sets Driver and serves; the caller leaves it nil and dispenses a
// *Conn.
type ProviderPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
	Driver cluster.Driver
}

// GRPCServer implements goplugin.GRPCPlugin.
func (p *ProviderPlugin) GRPCServer(b *goplugin.GRPCBroker, s *grpc.Server) error {
	NewProviderServer(p.Driver, b).Register(s)
	return nil
}

// GRPCClient implements goplugin.GRPCPlugin.
func (*ProviderPlugin) GRPCClient(_ context.Context, b *goplugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return &Conn{Conn: c, Broker: b}, nil
}

// AddonPlugin adapts an add-on driver to go-plugin, as ProviderPlugin does.
type AddonPlugin struct {
	goplugin.NetRPCUnsupportedPlugin
	Driver addon.Driver
}

// GRPCServer implements goplugin.GRPCPlugin.
func (p *AddonPlugin) GRPCServer(b *goplugin.GRPCBroker, s *grpc.Server) error {
	pluginv1.RegisterAddonServer(s, NewAddonServer(p.Driver, b))
	return nil
}

// GRPCClient implements goplugin.GRPCPlugin.
func (*AddonPlugin) GRPCClient(_ context.Context, b *goplugin.GRPCBroker, c *grpc.ClientConn) (any, error) {
	return &Conn{Conn: c, Broker: b}, nil
}

// optionsYAML is the YAML of options a caller passes a dialed driver: nil
// or what its Options returned.
func optionsYAML(name string, options any) ([]byte, error) {
	if options == nil || (reflect.ValueOf(options).Kind() == reflect.Pointer && reflect.ValueOf(options).IsNil()) {
		return nil, nil
	}
	o, ok := options.(*plugin.RawOptions)
	if !ok {
		return nil, &cluster.OptionsError{Provider: name, Problems: []string{
			fmt.Sprintf("options are %T, want *plugin.RawOptions", options),
		}}
	}
	return o.YAML()
}

func schemaFrom(info *pluginv1.DriverInfo) (*plugin.Schema, error) {
	if len(info.GetOptionsSchema()) == 0 {
		return nil, nil //nolint:nilnil // no schema: the driver takes no options
	}
	var s plugin.Schema
	if err := json.Unmarshal(info.GetOptionsSchema(), &s); err != nil {
		return nil, fmt.Errorf("the plugin's options schema: %w", err)
	}
	return &s, nil
}

func settingsOf(s cluster.Settings) *pluginv1.Settings {
	return &pluginv1.Settings{Owner: s.Owner, StateDir: s.StateDir, Env: s.Env}
}

// remoteDriver is a provider plugin's driver.
type remoteDriver struct {
	conn   *Conn
	client pluginv1.ProviderClient
	schema *plugin.Schema
	name   string
	kind   engine.SessionKind
}

// layeredDriver is a layered provider plugin's driver.
type layeredDriver struct{ *remoteDriver }

// NewProviderDriver asks the plugin on c for its driver and returns it as a
// cluster.Driver, or a cluster.LayeredDriver when it is layered.
func NewProviderDriver(ctx context.Context, c *Conn) (cluster.Driver, error) {
	client := pluginv1.NewProviderClient(c.Conn)
	info, err := client.Driver(ctx, &pluginv1.DriverRequest{})
	if err != nil {
		return nil, fromStatus(err)
	}
	schema, err := schemaFrom(info)
	if err != nil {
		return nil, err
	}
	d := &remoteDriver{
		conn: c, client: client, schema: schema, name: info.GetName(), kind: engine.SessionKind(info.GetSessionKind()),
	}
	if info.GetLayered() {
		return layeredDriver{d}, nil
	}
	return d, nil
}

func (d *remoteDriver) Name() string { return d.name }

// SessionKind implements cluster.KindedDriver: the kind the plugin reported,
// kubernetes when it named none.
func (d *remoteDriver) SessionKind() engine.SessionKind {
	if d.kind == "" {
		return engine.SessionKubernetes
	}
	return d.kind
}

// Options returns new raw options checked against the plugin's schema, or
// nil when the plugin takes none.
func (d *remoteDriver) Options() any {
	if d.schema == nil {
		return nil
	}
	return plugin.NewRawOptions(d.schema)
}

func (d *remoteDriver) open(
	ctx context.Context,
	options any,
	s cluster.Settings,
	r *pluginv1.OpenRequest,
) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	b, err := optionsYAML(d.name, options)
	if err != nil {
		return nil, err
	}
	r.OptionsYaml, r.Settings = b, settingsOf(s)
	reply, err := d.client.Open(ctx, r)
	if err != nil {
		return nil, fromStatus(err)
	}
	return NewProvider(d.conn.Conn, reply.GetId(), d.name), nil
}

func (d *remoteDriver) Open(ctx context.Context, options any, s cluster.Settings) (cluster.Provider, error) {
	return d.open(ctx, options, s, &pluginv1.OpenRequest{})
}

// OpenOn serves host to the plugin on the broker, for as long as the
// plugin runs, and opens the layered provider on it.
func (d layeredDriver) OpenOn(
	ctx context.Context, host cluster.Provider, hostRef cluster.Ref, options any, s cluster.Settings,
) (cluster.Provider, error) {
	if host == nil {
		return nil, &cluster.OptionsError{Provider: d.name, Problems: []string{"no host provider"}}
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	const hostID = "host"
	srv := NewProviderServer(nil, nil)
	srv.Add(hostID, host)
	id := d.conn.Broker.NextId()
	go d.conn.Broker.AcceptAndServe(id, func(opts []grpc.ServerOption) *grpc.Server {
		g := grpc.NewServer(opts...)
		srv.Register(g)
		return g
	})
	return d.open(ctx, options, s, &pluginv1.OpenRequest{
		HostBrokerId: id, HostId: hostID, HostName: host.Name(), HostRef: hostRef.Name,
	})
}

// remoteAddonDriver is an add-on plugin's driver.
type remoteAddonDriver struct {
	conn   *Conn
	client pluginv1.AddonClient
	schema *plugin.Schema
	name   string
}

// NewAddonDriver asks the plugin on c for its driver and returns it as an
// addon.Driver.
func NewAddonDriver(ctx context.Context, c *Conn) (addon.Driver, error) {
	client := pluginv1.NewAddonClient(c.Conn)
	info, err := client.Driver(ctx, &pluginv1.DriverRequest{})
	if err != nil {
		return nil, fromStatus(err)
	}
	schema, err := schemaFrom(info)
	if err != nil {
		return nil, err
	}
	return &remoteAddonDriver{conn: c, client: client, schema: schema, name: info.GetName()}, nil
}

func (d *remoteAddonDriver) Name() string { return d.name }

func (d *remoteAddonDriver) Options() any {
	if d.schema == nil {
		return nil
	}
	return plugin.NewRawOptions(d.schema)
}

func (d *remoteAddonDriver) Open(ctx context.Context, options any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	b, err := optionsYAML(d.name, options)
	if err != nil {
		return nil, err
	}
	reply, err := d.client.Open(ctx, &pluginv1.OpenRequest{OptionsYaml: b, Settings: settingsOf(s)})
	if err != nil {
		return nil, fromStatus(err)
	}
	return NewAddon(d.client, d.conn.Broker, reply, d.name), nil
}
