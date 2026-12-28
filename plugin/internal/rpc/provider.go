// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"github.com/blairham/stack-spec/engine"
	goplugin "github.com/hashicorp/go-plugin"
	"go.yaml.in/yaml/v3"
	"google.golang.org/grpc"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin"
	"github.com/blairham/cluster-providers/plugin/pluginv1"
)

// ProviderServer serves a cluster driver and the providers it opens. The
// caller serves one too, over the broker and with no driver, to lend a
// layered plugin its host provider.
type ProviderServer struct {
	pluginv1.UnimplementedProviderServer
	driver    cluster.Driver
	broker    *goplugin.GRPCBroker
	sessions  *Sessions
	providers map[string]opened
	next      int
	mu        sync.Mutex
}

// opened is a provider the server opened, and what to close with it.
type opened struct {
	p     cluster.Provider
	close func() error
}

// NewProviderServer returns a server of d's providers; d may be nil for a
// server of providers added with Add. Its sessions are served by Sessions.
func NewProviderServer(d cluster.Driver, broker *goplugin.GRPCBroker) *ProviderServer {
	return &ProviderServer{driver: d, broker: broker, sessions: NewSessions(true), providers: map[string]opened{}}
}

// Sessions is the session service of the sessions the server opens.
func (s *ProviderServer) Sessions() *Sessions { return s.sessions }

// Add serves p under id.
func (s *ProviderServer) Add(id string, p cluster.Provider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.providers[id] = opened{p: p}
}

// Register registers the provider and session services on g.
func (s *ProviderServer) Register(g *grpc.Server) {
	pluginv1.RegisterProviderServer(g, s)
	pluginv1.RegisterSessionServer(g, s.sessions)
}

func (s *ProviderServer) provider(id string) (cluster.Provider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.providers[id]
	if !ok {
		return nil, fmt.Errorf("no provider %q is open", id)
	}
	return o.p, nil
}

// Driver implements pluginv1.ProviderServer.
func (s *ProviderServer) Driver(context.Context, *pluginv1.DriverRequest) (*pluginv1.DriverInfo, error) {
	if s.driver == nil {
		return nil, toStatus(errors.New("no driver is served here"))
	}
	info := &pluginv1.DriverInfo{Name: s.driver.Name()}
	_, info.Layered = s.driver.(cluster.LayeredDriver)
	if k := cluster.SessionKindOf(s.driver); k != engine.SessionKubernetes {
		info.SessionKind = string(k)
	}
	schema, err := schemaOf(s.driver.Options())
	if err != nil {
		return nil, toStatus(err)
	}
	info.OptionsSchema = schema
	return info, nil
}

func schemaOf(options any) ([]byte, error) {
	if options == nil {
		return nil, nil
	}
	return json.Marshal(plugin.SchemaOf(options))
}

// decodeOptions decodes b strictly into want, a driver's zero options;
// unknown keys and bad values are a [*cluster.OptionsError].
func decodeOptions(name string, want any, b []byte) (any, error) {
	empty := len(bytes.TrimSpace(b)) == 0
	if want == nil {
		var v any
		if !empty && yaml.Unmarshal(b, &v) == nil && v != nil {
			if m, ok := v.(map[string]any); !ok || len(m) > 0 {
				return nil, &cluster.OptionsError{Provider: name, Problems: []string{"takes no options"}}
			}
		}
		return nil, nil //nolint:nilnil // no options for a driver that takes none
	}
	if empty {
		return want, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(want); err != nil && !errors.Is(err, io.EOF) {
		return nil, &cluster.OptionsError{Provider: name, Problems: []string{err.Error()}}
	}
	return want, nil
}

func toSettings(s *pluginv1.Settings) cluster.Settings {
	return cluster.Settings{Owner: s.GetOwner(), StateDir: s.GetStateDir(), Env: s.GetEnv()}
}

// Open implements pluginv1.ProviderServer.
func (s *ProviderServer) Open(ctx context.Context, r *pluginv1.OpenRequest) (*pluginv1.OpenReply, error) {
	if s.driver == nil {
		return nil, toStatus(errors.New("no driver is served here"))
	}
	name := s.driver.Name()
	options, err := decodeOptions(name, s.driver.Options(), r.GetOptionsYaml())
	if err != nil {
		return nil, toStatus(err)
	}
	settings := toSettings(r.GetSettings())
	var (
		p       cluster.Provider
		closeFn func() error
	)
	if r.GetHostBrokerId() == 0 {
		p, err = s.driver.Open(ctx, options, settings)
	} else {
		p, closeFn, err = s.openOn(ctx, r, options, settings)
	}
	if err != nil {
		return nil, toStatus(err)
	}
	if p == nil {
		return nil, toStatus(fmt.Errorf("%s: the driver returned no provider", name))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	id := "p" + strconv.Itoa(s.next)
	s.providers[id] = opened{p: p, close: closeFn}
	return &pluginv1.OpenReply{Id: id}, nil
}

// openOn opens a layered provider on the host the caller serves on the
// broker.
func (s *ProviderServer) openOn(
	ctx context.Context, r *pluginv1.OpenRequest, options any, settings cluster.Settings,
) (cluster.Provider, func() error, error) {
	ld, ok := s.driver.(cluster.LayeredDriver)
	if !ok {
		return nil, nil, &cluster.OptionsError{
			Provider: s.driver.Name(),
			Problems: []string{"the provider is not layered on a host"},
		}
	}
	if s.broker == nil {
		return nil, nil, errors.New("no broker to reach the host through")
	}
	conn, err := s.broker.Dial(r.GetHostBrokerId())
	if err != nil {
		return nil, nil, fmt.Errorf("reaching the host provider: %w", err)
	}
	host := NewProvider(conn, r.GetHostId(), r.GetHostName())
	p, err := ld.OpenOn(ctx, host, cluster.Ref{Name: r.GetHostRef()}, options, settings)
	if err != nil {
		_ = conn.Close() //nolint:errcheck // opening failed already; that error is the one to report
		return nil, nil, err
	}
	return p, conn.Close, nil
}

// Close implements pluginv1.ProviderServer.
func (s *ProviderServer) Close(_ context.Context, r *pluginv1.IDRequest) (*pluginv1.Empty, error) {
	s.mu.Lock()
	o, ok := s.providers[r.GetId()]
	delete(s.providers, r.GetId())
	s.mu.Unlock()
	if ok && o.close != nil {
		if err := o.close(); err != nil {
			return nil, toStatus(err)
		}
	}
	return &pluginv1.Empty{}, nil
}

// Lookup implements pluginv1.ProviderServer.
func (s *ProviderServer) Lookup(ctx context.Context, r *pluginv1.RefRequest) (*pluginv1.JSON, error) {
	p, err := s.provider(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	info, err := p.Lookup(ctx, cluster.Ref{Name: r.GetRef()})
	if err != nil {
		return nil, toStatus(err)
	}
	return jsonReply(info)
}

// Ensure implements pluginv1.ProviderServer.
func (s *ProviderServer) Ensure(r *pluginv1.EnsureRequest, stream grpc.ServerStreamingServer[pluginv1.Progress]) error {
	p, err := s.provider(r.GetId())
	if err != nil {
		return toStatus(err)
	}
	return streamed(stream, func(ctx context.Context) (any, error) {
		return p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: r.GetRef()}, Adopt: r.GetAdopt()})
	})
}

// Delete implements pluginv1.ProviderServer.
func (s *ProviderServer) Delete(r *pluginv1.RefRequest, stream grpc.ServerStreamingServer[pluginv1.Progress]) error {
	p, err := s.provider(r.GetId())
	if err != nil {
		return toStatus(err)
	}
	return streamed(stream, func(ctx context.Context) (any, error) {
		return struct{}{}, p.Delete(ctx, cluster.Ref{Name: r.GetRef()})
	})
}

// OpenSession implements pluginv1.ProviderServer.
func (s *ProviderServer) OpenSession(ctx context.Context, r *pluginv1.RefRequest) (*pluginv1.SessionData, error) {
	p, err := s.provider(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	sess, err := p.Open(ctx, cluster.Ref{Name: r.GetRef()})
	if err != nil {
		return nil, toStatus(err)
	}
	d, err := s.sessions.Add(sess)
	if err != nil {
		_ = sess.Close() //nolint:errcheck // registering failed already; that error is the one to report
		return nil, toStatus(err)
	}
	return d, nil
}

// DescribeCluster implements pluginv1.ProviderServer.
func (s *ProviderServer) DescribeCluster(ctx context.Context, r *pluginv1.RefRequest) (*pluginv1.JSON, error) {
	p, err := s.provider(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	d, err := p.Describe(ctx, cluster.Ref{Name: r.GetRef()})
	if err != nil {
		return nil, toStatus(err)
	}
	return jsonReply(d)
}

func (s *ProviderServer) grant(r *pluginv1.GrantRequest) (cluster.Provider, cluster.Grant, error) {
	p, err := s.provider(r.GetId())
	if err != nil {
		return nil, cluster.Grant{}, err
	}
	var g cluster.Grant
	if err := json.Unmarshal(r.GetGrantJson(), &g); err != nil {
		return nil, cluster.Grant{}, err
	}
	return p, g, nil
}

// Grant implements pluginv1.ProviderServer.
func (s *ProviderServer) Grant(ctx context.Context, r *pluginv1.GrantRequest) (*pluginv1.Empty, error) {
	p, g, err := s.grant(r)
	if err == nil {
		err = p.Grant(ctx, cluster.Ref{Name: r.GetRef()}, g)
	}
	if err != nil {
		return nil, toStatus(err)
	}
	return &pluginv1.Empty{}, nil
}

// Revoke implements pluginv1.ProviderServer.
func (s *ProviderServer) Revoke(ctx context.Context, r *pluginv1.GrantRequest) (*pluginv1.Empty, error) {
	p, g, err := s.grant(r)
	if err == nil {
		err = p.Revoke(ctx, cluster.Ref{Name: r.GetRef()}, g)
	}
	if err != nil {
		return nil, toStatus(err)
	}
	return &pluginv1.Empty{}, nil
}

// Grants implements pluginv1.ProviderServer.
func (s *ProviderServer) Grants(ctx context.Context, r *pluginv1.RefRequest) (*pluginv1.JSON, error) {
	p, err := s.provider(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	gs, err := p.Grants(ctx, cluster.Ref{Name: r.GetRef()})
	if err != nil {
		return nil, toStatus(err)
	}
	return jsonReply(gs)
}

// remoteProvider is a provider served on the other side of the wire.
type remoteProvider struct {
	client   pluginv1.ProviderClient
	sessions pluginv1.SessionClient
	id, name string
}

// NewProvider is the provider served as id on conn.
func NewProvider(conn *grpc.ClientConn, id, name string) cluster.Provider {
	return &remoteProvider{
		client: pluginv1.NewProviderClient(conn), sessions: pluginv1.NewSessionClient(conn), id: id, name: name,
	}
}

func (p *remoteProvider) Name() string { return p.name }

func (p *remoteProvider) ref(ref cluster.Ref) *pluginv1.RefRequest {
	return &pluginv1.RefRequest{Id: p.id, Ref: ref.Name}
}

func decodeJSON[T any](r *pluginv1.JSON, err error) (*T, error) {
	if err != nil {
		return nil, fromStatus(err)
	}
	var v T
	if err := json.Unmarshal(r.GetJson(), &v); err != nil {
		return nil, err
	}
	return &v, nil
}

func (p *remoteProvider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	return decodeJSON[cluster.Info](p.client.Lookup(ctx, p.ref(ref)))
}

func (p *remoteProvider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	stream, err := p.client.Ensure(ctx, &pluginv1.EnsureRequest{Id: p.id, Ref: req.Ref.Name, Adopt: req.Adopt})
	var info cluster.Info
	if rerr := receive(ctx, stream, err, &info); rerr != nil {
		return nil, rerr
	}
	return &info, nil
}

func (p *remoteProvider) Delete(ctx context.Context, ref cluster.Ref) error {
	stream, err := p.client.Delete(ctx, p.ref(ref))
	return receive(ctx, stream, err, nil)
}

func (p *remoteProvider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	d, err := p.client.OpenSession(ctx, p.ref(ref))
	if err != nil {
		return nil, fromStatus(err)
	}
	s, err := NewSession(p.sessions, d, nil)
	if err != nil {
		// Decoding failed already; that error is the one to report.
		id := &pluginv1.IDRequest{Id: d.GetId()}
		_, _ = p.sessions.Close(ctx, id) //nolint:errcheck // see above
		return nil, err
	}
	return s, nil
}

func (p *remoteProvider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	return decodeJSON[cluster.Description](p.client.DescribeCluster(ctx, p.ref(ref)))
}

func (p *remoteProvider) grant(ref cluster.Ref, g cluster.Grant) (*pluginv1.GrantRequest, error) {
	b, err := json.Marshal(g)
	if err != nil {
		return nil, err
	}
	return &pluginv1.GrantRequest{Id: p.id, Ref: ref.Name, GrantJson: b}, nil
}

func (p *remoteProvider) Grant(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	r, err := p.grant(ref, g)
	if err != nil {
		return err
	}
	_, err = p.client.Grant(ctx, r)
	return fromStatus(err)
}

func (p *remoteProvider) Revoke(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	r, err := p.grant(ref, g)
	if err != nil {
		return err
	}
	_, err = p.client.Revoke(ctx, r)
	return fromStatus(err)
}

func (p *remoteProvider) Grants(ctx context.Context, ref cluster.Ref) ([]cluster.Grant, error) {
	gs, err := decodeJSON[[]cluster.Grant](p.client.Grants(ctx, p.ref(ref)))
	if err != nil {
		return nil, err
	}
	return *gs, nil
}
