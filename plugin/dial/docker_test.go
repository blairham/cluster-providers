// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dial_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
)

// daemonDriver makes providers whose sessions are docker sessions, to a
// daemon that is not there: the endpoint is only data.
type daemonDriver struct{}

func (daemonDriver) Name() string                    { return "daemon" }
func (daemonDriver) Options() any                    { return nil }
func (daemonDriver) SessionKind() engine.SessionKind { return engine.SessionDocker }

func (daemonDriver) Open(_ context.Context, _ any, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return daemonProvider{NoGrants: cluster.NoGrants{Provider: "daemon"}}, nil
}

type daemonProvider struct{ cluster.NoGrants }

func (daemonProvider) Name() string { return "daemon" }

func (daemonProvider) Lookup(_ context.Context, ref cluster.Ref) (*cluster.Info, error) {
	return &cluster.Info{Ref: ref, Provider: "daemon", ID: "engine-1"}, nil
}

func (p daemonProvider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	return p.Lookup(ctx, req.Ref)
}

func (daemonProvider) Delete(context.Context, cluster.Ref) error { return nil }

func (daemonProvider) Open(_ context.Context, ref cluster.Ref) (cluster.Session, error) {
	return daemonSession{name: ref.Name}, nil
}

func (daemonProvider) Describe(_ context.Context, ref cluster.Ref) (*cluster.Description, error) {
	return &cluster.Description{Info: cluster.Info{Ref: ref, Provider: "daemon", ID: "engine-1"}}, nil
}

// The TLS material a daemon session hands out.
var (
	daemonCA   = []byte("ca pem")
	daemonCert = []byte("cert pem")
	daemonKey  = []byte("key pem")
)

type daemonSession struct{ name string }

func (s daemonSession) Cluster() engine.Cluster {
	return engine.Cluster{Provider: "daemon", Name: s.name, ID: "engine-1"}
}

func (daemonSession) Kubeconfig(context.Context) ([]byte, error) { return nil, engine.ErrNotKubernetes }
func (daemonSession) Kind() engine.SessionKind                   { return engine.SessionDocker }

func (daemonSession) Docker(context.Context) (engine.DockerEndpoint, error) {
	return engine.DockerEndpoint{
		Host: "tcp://daemon.example.dev:2376",
		TLS:  &engine.DockerTLS{CA: daemonCA, Cert: daemonCert, Key: daemonKey},
	}, nil
}
func (daemonSession) Capabilities() cluster.Capabilities { return cluster.Capabilities{} }
func (daemonSession) Host() (cluster.Session, bool)      { return nil, false }
func (daemonSession) Names() cluster.NameMap             { return nil }
func (daemonSession) Close() error                       { return nil }

func TestDockerSessionsCrossTheWire(t *testing.T) {
	f := newFixture(t)
	d := provider(t, f, "daemon")
	if got := cluster.SessionKindOf(d); got != engine.SessionDocker {
		t.Errorf("the dialed driver's session kind = %q, want docker", got)
	}
	if got := cluster.SessionKindOf(provider(t, f, "memory")); got != engine.SessionKubernetes {
		t.Errorf("a kubernetes plugin's session kind = %q", got)
	}
	p, err := d.Open(t.Context(), nil, owner)
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.Open(t.Context(), cluster.Ref{Name: "default"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if k := engine.KindOf(s); k != engine.SessionDocker {
		t.Fatalf("the session's kind = %q, want docker", k)
	}
	ds, ok := s.(engine.DockerSession)
	if !ok {
		t.Fatal("a docker session is not an engine.DockerSession on this side")
	}
	ep, err := ds.Docker(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if ep.Host != "tcp://daemon.example.dev:2376" || ep.TLS == nil ||
		!bytes.Equal(ep.TLS.CA, daemonCA) || !bytes.Equal(ep.TLS.Cert, daemonCert) || !bytes.Equal(ep.TLS.Key, daemonKey) {
		t.Errorf("endpoint %+v", ep)
	}
	if _, err := s.Kubeconfig(t.Context()); !errors.Is(err, engine.ErrNotKubernetes) {
		t.Errorf("Kubeconfig on a docker session = %v, want engine.ErrNotKubernetes", err)
	}
}

func TestAKubernetesSessionHasNoDockerEndpoint(t *testing.T) {
	f := newFixture(t)
	p, err := provider(t, f, "memory").Open(t.Context(), nil, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	s, err := p.Open(t.Context(), cluster.Ref{Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if k := engine.KindOf(s); k != engine.SessionKubernetes {
		t.Errorf("a kubernetes session's kind = %q", k)
	}
	if _, ok := s.(engine.DockerSession); ok {
		t.Error("a kubernetes session is an engine.DockerSession")
	}
}
