// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rpc

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin/pluginv1"
)

// Sessions serves the sessions one side holds to the other: the sessions a
// provider plugin opened, or a session a caller hands an add-on plugin.
type Sessions struct {
	pluginv1.UnimplementedSessionServer
	// byID are the sessions, and the host sessions they own.
	byID map[string]cluster.Session
	// owned maps a session to the ids of the host sessions it owns.
	owned map[string][]string
	// owner is false for sessions the caller only lends: Close leaves them
	// open, since their owner closes them.
	owner bool
	next  int
	mu    sync.Mutex
}

// NewSessions returns an empty set. With owner set, Close closes a session;
// without, it only forgets it.
func NewSessions(owner bool) *Sessions {
	return &Sessions{byID: map[string]cluster.Session{}, owned: map[string][]string{}, owner: owner}
}

// Add registers s, and its host sessions, and returns it as data.
func (ss *Sessions) Add(s cluster.Session) (*pluginv1.SessionData, error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	d, ids, err := ss.add(s)
	if err != nil {
		for _, id := range ids {
			delete(ss.byID, id)
		}
		return nil, err
	}
	ss.owned[d.GetId()] = ids[1:]
	return d, nil
}

func (ss *Sessions) add(s cluster.Session) (*pluginv1.SessionData, []string, error) {
	ss.next++
	id := "s" + strconv.Itoa(ss.next)
	cl, err := json.Marshal(s.Cluster())
	if err != nil {
		return nil, nil, err
	}
	caps, err := json.Marshal(s.Capabilities())
	if err != nil {
		return nil, nil, err
	}
	ss.byID[id] = s
	_, nodes := s.(cluster.NodeAccess)
	d := &pluginv1.SessionData{
		Id: id, ClusterJson: cl, CapabilitiesJson: caps, Names: s.Names() != nil, NodeAccess: nodes,
	}
	if k := engine.KindOf(s); k != engine.SessionKubernetes {
		d.Kind = string(k)
	}
	ids := []string{id}
	if h, ok := s.Host(); ok && h != nil {
		hd, hids, herr := ss.add(h)
		ids = append(ids, hids...)
		if herr != nil {
			return nil, ids, herr
		}
		d.Host = hd
	}
	return d, ids, nil
}

func (ss *Sessions) get(id string) (cluster.Session, error) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	s, ok := ss.byID[id]
	if !ok {
		return nil, fmt.Errorf("no session %q", id)
	}
	return s, nil
}

// Kubeconfig implements pluginv1.SessionServer.
func (ss *Sessions) Kubeconfig(ctx context.Context, r *pluginv1.IDRequest) (*pluginv1.KubeconfigReply, error) {
	s, err := ss.get(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	kc, err := s.Kubeconfig(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	return &pluginv1.KubeconfigReply{Kubeconfig: kc}, nil
}

// HostObject implements pluginv1.SessionServer.
func (ss *Sessions) HostObject(_ context.Context, r *pluginv1.HostObjectRequest) (*pluginv1.HostObjectReply, error) {
	s, err := ss.get(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	var obj cluster.Object
	if jerr := json.Unmarshal(r.GetObjectJson(), &obj); jerr != nil {
		return nil, toStatus(jerr)
	}
	names := s.Names()
	if names == nil {
		return &pluginv1.HostObjectReply{}, nil
	}
	host, ok := names.HostObject(obj)
	if !ok {
		return &pluginv1.HostObjectReply{}, nil
	}
	b, err := json.Marshal(host)
	if err != nil {
		return nil, toStatus(err)
	}
	return &pluginv1.HostObjectReply{Ok: true, ObjectJson: b}, nil
}

// Nodes implements pluginv1.SessionServer.
func (ss *Sessions) Nodes(ctx context.Context, r *pluginv1.IDRequest) (*pluginv1.JSON, error) {
	s, err := ss.get(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	na, ok := s.(cluster.NodeAccess)
	if !ok {
		return nil, toStatus(&cluster.UnsupportedError{Provider: s.Cluster().Provider, Op: "node access"})
	}
	n, err := na.Nodes(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	return jsonReply(n)
}

// Docker implements pluginv1.SessionServer.
func (ss *Sessions) Docker(ctx context.Context, r *pluginv1.IDRequest) (*pluginv1.DockerReply, error) {
	s, err := ss.get(r.GetId())
	if err != nil {
		return nil, toStatus(err)
	}
	ds, ok := s.(engine.DockerSession)
	if !ok || ds.Kind() != engine.SessionDocker {
		return nil, toStatus(&cluster.UnsupportedError{Provider: s.Cluster().Provider, Op: "docker endpoint"})
	}
	ep, err := ds.Docker(ctx)
	if err != nil {
		return nil, toStatus(err)
	}
	reply := &pluginv1.DockerReply{Host: ep.Host}
	if ep.TLS != nil {
		reply.Tls, reply.TlsCa, reply.TlsCert, reply.TlsKey = true, ep.TLS.CA, ep.TLS.Cert, ep.TLS.Key
	}
	return reply, nil
}

// Close implements pluginv1.SessionServer: it closes the session when this
// side owns it, and forgets it and the host sessions it owns.
func (ss *Sessions) Close(_ context.Context, r *pluginv1.IDRequest) (*pluginv1.Empty, error) {
	ss.mu.Lock()
	s, ok := ss.byID[r.GetId()]
	for _, id := range append(ss.owned[r.GetId()], r.GetId()) {
		delete(ss.byID, id)
	}
	delete(ss.owned, r.GetId())
	ss.mu.Unlock()
	if ok && ss.owner {
		if err := s.Close(); err != nil {
			return nil, toStatus(err)
		}
	}
	return &pluginv1.Empty{}, nil
}

// CloseAll closes and forgets every session, as when the plugin stops.
func (ss *Sessions) CloseAll() {
	ss.mu.Lock()
	ids := make([]string, 0, len(ss.owned))
	for id := range ss.owned {
		ids = append(ids, id)
	}
	ss.mu.Unlock()
	for _, id := range ids {
		// Shutting down: nobody is left to report to.
		r := &pluginv1.IDRequest{Id: id}
		_, _ = ss.Close(context.Background(), r) //nolint:errcheck // see above
	}
}

func jsonReply(v any) (*pluginv1.JSON, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, toStatus(err)
	}
	return &pluginv1.JSON{Json: b}, nil
}

// hostObjectTimeout bounds a name-map lookup, which has no context.
const hostObjectTimeout = 30 * time.Second

// remoteSession is a session served on the other side of the wire.
type remoteSession struct {
	client  pluginv1.SessionClient
	host    cluster.Session
	closeFn func() error
	id      string
	cluster engine.Cluster
	caps    cluster.Capabilities
	once    sync.Once
	names   bool
	// owned is true when closing this session closes it on the other
	// side; a host session is closed by the session that owns it.
	owned bool
}

// nodeSession is a remote session with node access.
type nodeSession struct{ *remoteSession }

// Nodes implements cluster.NodeAccess.
func (s nodeSession) Nodes(ctx context.Context) (*cluster.Nodes, error) {
	r, err := s.client.Nodes(ctx, &pluginv1.IDRequest{Id: s.id})
	if err != nil {
		return nil, fromStatus(err)
	}
	var n cluster.Nodes
	if err := json.Unmarshal(r.GetJson(), &n); err != nil {
		return nil, err
	}
	return &n, nil
}

// NewSession is the session d describes, reached through c. Closing it
// closes it on the other side and then runs closeFn, if any.
func NewSession(c pluginv1.SessionClient, d *pluginv1.SessionData, closeFn func() error) (cluster.Session, error) {
	return newSession(c, d, true, closeFn)
}

func newSession(
	c pluginv1.SessionClient,
	d *pluginv1.SessionData,
	owned bool,
	closeFn func() error,
) (cluster.Session, error) {
	s := &remoteSession{client: c, id: d.GetId(), names: d.GetNames(), owned: owned, closeFn: closeFn}
	if err := json.Unmarshal(d.GetClusterJson(), &s.cluster); err != nil {
		return nil, fmt.Errorf("session %s's cluster: %w", d.GetId(), err)
	}
	if err := json.Unmarshal(d.GetCapabilitiesJson(), &s.caps); err != nil {
		return nil, fmt.Errorf("session %s's capabilities: %w", d.GetId(), err)
	}
	if d.GetHost() != nil {
		h, err := newSession(c, d.GetHost(), false, nil)
		if err != nil {
			return nil, err
		}
		s.host = h
	}
	switch k := engine.SessionKind(d.GetKind()); k {
	case "", engine.SessionKubernetes:
	case engine.SessionDocker:
		return dockerSession{s}, nil
	default:
		return nil, fmt.Errorf("session %s is of kind %q, which this side does not know", d.GetId(), k)
	}
	if d.GetNodeAccess() {
		return nodeSession{s}, nil
	}
	return s, nil
}

// dockerSession is a remote session of kind docker: an
// engine.DockerSession.
type dockerSession struct{ *remoteSession }

// Kind implements engine.KindedSession.
func (dockerSession) Kind() engine.SessionKind { return engine.SessionDocker }

// Docker implements engine.DockerSession.
func (s dockerSession) Docker(ctx context.Context) (engine.DockerEndpoint, error) {
	r, err := s.client.Docker(ctx, &pluginv1.IDRequest{Id: s.id})
	if err != nil {
		return engine.DockerEndpoint{}, fromStatus(err)
	}
	ep := engine.DockerEndpoint{Host: r.GetHost()}
	if r.GetTls() {
		ep.TLS = &engine.DockerTLS{CA: r.GetTlsCa(), Cert: r.GetTlsCert(), Key: r.GetTlsKey()}
	}
	return ep, nil
}

func (s *remoteSession) Cluster() engine.Cluster            { return s.cluster }
func (s *remoteSession) Capabilities() cluster.Capabilities { return s.caps }

func (s *remoteSession) Kubeconfig(ctx context.Context) ([]byte, error) {
	r, err := s.client.Kubeconfig(ctx, &pluginv1.IDRequest{Id: s.id})
	if err != nil {
		return nil, fromStatus(err)
	}
	return r.GetKubeconfig(), nil
}

func (s *remoteSession) Host() (cluster.Session, bool) {
	if s.host == nil {
		return nil, false
	}
	return s.host, true
}

func (s *remoteSession) Names() cluster.NameMap {
	if !s.names {
		return nil
	}
	return remoteNames{s}
}

// Close closes the session on the other side, once.
func (s *remoteSession) Close() error {
	var err error
	s.once.Do(func() {
		if s.owned {
			ctx, cancel := context.WithTimeout(context.Background(), hostObjectTimeout)
			defer cancel()
			if _, cerr := s.client.Close(ctx, &pluginv1.IDRequest{Id: s.id}); cerr != nil {
				err = fromStatus(cerr)
			}
		}
		if s.closeFn != nil {
			if cerr := s.closeFn(); err == nil {
				err = cerr
			}
		}
	})
	return err
}

// remoteNames is a session's name map across the wire. The interface has
// no context or error, so a lookup that fails reads as no host object.
type remoteNames struct{ s *remoteSession }

func (n remoteNames) HostObject(obj cluster.Object) (cluster.Object, bool) {
	b, err := json.Marshal(obj)
	if err != nil {
		return cluster.Object{}, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), hostObjectTimeout)
	defer cancel()
	r, err := n.s.client.HostObject(ctx, &pluginv1.HostObjectRequest{Id: n.s.id, ObjectJson: b})
	if err != nil || !r.GetOk() {
		return cluster.Object{}, false
	}
	var host cluster.Object
	if json.Unmarshal(r.GetObjectJson(), &host) != nil {
		return cluster.Object{}, false
	}
	return host, true
}
