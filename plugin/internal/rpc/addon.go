// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rpc

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"

	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin/pluginv1"
)

// AddonServer serves an add-on driver and the add-ons it opens. Each call
// that needs a cluster reaches the session the caller serves on the broker.
type AddonServer struct {
	pluginv1.UnimplementedAddonServer
	driver addon.Driver
	broker *goplugin.GRPCBroker
	addons map[string]addon.Addon
	next   int
	mu     sync.Mutex
}

// NewAddonServer returns a server of d's add-ons.
func NewAddonServer(d addon.Driver, broker *goplugin.GRPCBroker) *AddonServer {
	return &AddonServer{driver: d, broker: broker, addons: map[string]addon.Addon{}}
}

// Driver implements pluginv1.AddonServer.
func (s *AddonServer) Driver(context.Context, *pluginv1.DriverRequest) (*pluginv1.DriverInfo, error) {
	schema, err := schemaOf(s.driver.Options())
	if err != nil {
		return nil, toStatus(err)
	}
	return &pluginv1.DriverInfo{Name: s.driver.Name(), OptionsSchema: schema}, nil
}

// Open implements pluginv1.AddonServer.
func (s *AddonServer) Open(ctx context.Context, r *pluginv1.OpenRequest) (*pluginv1.OpenReply, error) {
	name := s.driver.Name()
	options, err := decodeOptions(name, s.driver.Options(), r.GetOptionsYaml())
	if err != nil {
		return nil, toStatus(err)
	}
	a, err := s.driver.Open(ctx, options, toSettings(r.GetSettings()))
	if err != nil {
		return nil, toStatus(err)
	}
	if a == nil {
		return nil, toStatus(fmt.Errorf("%s: the driver returned no add-on", name))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	id := "a" + strconv.Itoa(s.next)
	s.addons[id] = a
	_, outputs := a.(addon.Outputter)
	return &pluginv1.OpenReply{Id: id, Outputs: outputs}, nil
}

func (s *AddonServer) addon(id string) (addon.Addon, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.addons[id]
	if !ok {
		return nil, fmt.Errorf("no add-on %q is open", id)
	}
	return a, nil
}

// session reaches the session the caller serves for one call, and returns
// it with what closes the connection.
func (s *AddonServer) session(d *pluginv1.SessionData) (cluster.Session, func() error, error) {
	if d == nil || d.GetBrokerId() == 0 {
		return nil, nil, errors.New("no session to install on")
	}
	return ReceiveSession(s.broker, d)
}

// ReceiveSession reaches a session the other side lends on broker
// ([LendSession]), and returns it with what drops the connection. The
// lender owns the session: closing it here only drops the connection.
func ReceiveSession(broker *goplugin.GRPCBroker, d *pluginv1.SessionData) (cluster.Session, func() error, error) {
	if d == nil || d.GetBrokerId() == 0 {
		return nil, nil, errors.New("no session was lent")
	}
	if broker == nil {
		return nil, nil, errors.New("no broker to reach the session through")
	}
	conn, err := broker.Dial(d.GetBrokerId())
	if err != nil {
		return nil, nil, fmt.Errorf("reaching the session: %w", err)
	}
	sess, err := newSession(pluginv1.NewSessionClient(conn), d, false, nil)
	if err != nil {
		_ = conn.Close() //nolint:errcheck // the session failed already; that error is the one to report
		return nil, nil, err
	}
	return sess, conn.Close, nil
}

// withSession runs op on the add-on and the session of r.
func (s *AddonServer) withSession(
	r *pluginv1.AddonRequest, op func(addon.Addon, cluster.Session) (any, error),
) (any, error) {
	a, err := s.addon(r.GetId())
	if err != nil {
		return nil, err
	}
	sess, closeFn, err := s.session(r.GetSession())
	if err != nil {
		return nil, err
	}
	defer func() { _ = closeFn() }() //nolint:errcheck // the call has its result; closing a borrowed connection adds nothing
	return op(a, sess)
}

// Install implements pluginv1.AddonServer.
func (s *AddonServer) Install(r *pluginv1.AddonRequest, stream grpc.ServerStreamingServer[pluginv1.Progress]) error {
	return streamed(stream, func(ctx context.Context) (any, error) {
		return s.withSession(r, func(a addon.Addon, sess cluster.Session) (any, error) {
			return a.Install(ctx, sess)
		})
	})
}

// Uninstall implements pluginv1.AddonServer.
func (s *AddonServer) Uninstall(r *pluginv1.AddonRequest, stream grpc.ServerStreamingServer[pluginv1.Progress]) error {
	return streamed(stream, func(ctx context.Context) (any, error) {
		return s.withSession(r, func(a addon.Addon, sess cluster.Session) (any, error) {
			return struct{}{}, a.Uninstall(ctx, sess)
		})
	})
}

// Status implements pluginv1.AddonServer.
func (s *AddonServer) Status(ctx context.Context, r *pluginv1.AddonRequest) (*pluginv1.JSON, error) {
	st, err := s.withSession(r, func(a addon.Addon, sess cluster.Session) (any, error) {
		return a.Status(ctx, sess)
	})
	if err != nil {
		return nil, toStatus(err)
	}
	return jsonReply(st)
}

// Outputs implements pluginv1.AddonServer.
func (s *AddonServer) Outputs(ctx context.Context, r *pluginv1.IDRequest) (*pluginv1.JSON, error) {
	a, err := s.addon(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	o, ok := a.(addon.Outputter)
	if !ok {
		return nil, toStatus(&cluster.UnsupportedError{Provider: a.Name(), Op: "outputs"})
	}
	out, err := o.Outputs(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	return jsonReply(out)
}

// Close implements pluginv1.AddonServer.
func (s *AddonServer) Close(_ context.Context, r *pluginv1.IDRequest) (*pluginv1.Empty, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.addons, r.GetId())
	return &pluginv1.Empty{}, nil
}

// remoteAddon is an add-on served by a plugin. Its calls that need a
// cluster serve the session to the plugin on the broker for their length.
type remoteAddon struct {
	client pluginv1.AddonClient
	broker *goplugin.GRPCBroker
	id     string
	name   string
}

// outputsAddon is a remote add-on that offers outputs.
type outputsAddon struct{ *remoteAddon }

// Outputs implements addon.Outputter.
func (a outputsAddon) Outputs(ctx context.Context) (*addon.Outputs, error) {
	return decodeJSON[addon.Outputs](a.client.Outputs(ctx, &pluginv1.IDRequest{Id: a.id}))
}

// NewAddon is the add-on the plugin behind client opened, as its reply
// describes it.
func NewAddon(
	client pluginv1.AddonClient,
	broker *goplugin.GRPCBroker,
	r *pluginv1.OpenReply,
	name string,
) addon.Addon {
	a := &remoteAddon{client: client, broker: broker, id: r.GetId(), name: name}
	if r.GetOutputs() {
		return outputsAddon{a}
	}
	return a
}

func (a *remoteAddon) Name() string { return a.name }

// lend serves sess on the broker until the returned function is called,
// and returns it as data naming that connection.
func (a *remoteAddon) lend(sess cluster.Session) (*pluginv1.SessionData, func(), error) {
	return LendSession(a.broker, sess)
}

// LendSession serves sess on broker until the returned function is called,
// and returns it as data naming that connection, for the other side's
// [ReceiveSession]. sess stays the caller's: the other side cannot close
// it.
func LendSession(broker *goplugin.GRPCBroker, sess cluster.Session) (*pluginv1.SessionData, func(), error) {
	if sess == nil {
		return nil, nil, errors.New("no session")
	}
	if broker == nil {
		return nil, nil, errors.New("no broker to lend the session on")
	}
	ss := NewSessions(false)
	d, err := ss.Add(sess)
	if err != nil {
		return nil, nil, err
	}
	id := broker.NextId()
	setBroker(d, id)
	var (
		mu  sync.Mutex
		srv *grpc.Server
	)
	go broker.AcceptAndServe(id, func(opts []grpc.ServerOption) *grpc.Server {
		g := grpc.NewServer(opts...)
		pluginv1.RegisterSessionServer(g, ss)
		mu.Lock()
		srv = g
		mu.Unlock()
		return g
	})
	return d, func() {
		mu.Lock()
		defer mu.Unlock()
		if srv != nil {
			srv.Stop()
		}
	}, nil
}

func setBroker(d *pluginv1.SessionData, id uint32) {
	for ; d != nil; d = d.GetHost() {
		d.BrokerId = id
	}
}

func (a *remoteAddon) request(sess cluster.Session) (*pluginv1.AddonRequest, func(), error) {
	d, stop, err := a.lend(sess)
	if err != nil {
		return nil, nil, err
	}
	return &pluginv1.AddonRequest{Id: a.id, Session: d}, stop, nil
}

func (a *remoteAddon) Install(ctx context.Context, sess cluster.Session) (*addon.Status, error) {
	r, stop, err := a.request(sess)
	if err != nil {
		return nil, err
	}
	defer stop()
	stream, err := a.client.Install(ctx, r)
	var st addon.Status
	if rerr := receive(ctx, stream, err, &st); rerr != nil {
		return nil, rerr
	}
	return &st, nil
}

func (a *remoteAddon) Status(ctx context.Context, sess cluster.Session) (*addon.Status, error) {
	r, stop, err := a.request(sess)
	if err != nil {
		return nil, err
	}
	defer stop()
	return decodeJSON[addon.Status](a.client.Status(ctx, r))
}

func (a *remoteAddon) Uninstall(ctx context.Context, sess cluster.Session) error {
	r, stop, err := a.request(sess)
	if err != nil {
		return err
	}
	defer stop()
	stream, err := a.client.Uninstall(ctx, r)
	return receive(ctx, stream, err, nil)
}
