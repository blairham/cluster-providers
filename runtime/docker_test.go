// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package runtime_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/runtime"
)

// daemonDriver makes providers of docker sessions to a daemon that is only
// data: the one cluster is the daemon, which always exists.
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

type daemonSession struct{ name string }

func (s daemonSession) Cluster() engine.Cluster {
	return engine.Cluster{Provider: "daemon", Name: s.name, ID: "engine-1"}
}

func (daemonSession) Kubeconfig(context.Context) ([]byte, error) { return nil, engine.ErrNotKubernetes }
func (daemonSession) Kind() engine.SessionKind                   { return engine.SessionDocker }

func (daemonSession) Docker(context.Context) (engine.DockerEndpoint, error) {
	return engine.DockerEndpoint{Host: "unix:///run/fake.sock"}, nil
}
func (daemonSession) Capabilities() cluster.Capabilities { return cluster.Capabilities{} }
func (daemonSession) Host() (cluster.Session, bool)      { return nil, false }
func (daemonSession) Names() cluster.NameMap             { return nil }
func (daemonSession) Close() error                       { return nil }

func daemonRuntime(t *testing.T) (*runtime.Runtime, *[]string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KUBECONFIG", filepath.Join(dir, "absent"))
	notes := &[]string{}
	providers := cluster.NewRegistry()
	addons := addon.NewRegistry()
	if err := errors.Join(
		providers.Register(daemonDriver{}), providers.Register(vclusterDriver{}),
		addons.Register(noteDriver{log: notes}),
	); err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.New(runtime.Options{Tool: "runtime-test", Owner: "test", Providers: providers, Addons: addons})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() }) //nolint:errcheck // the test is over
	return rt, notes
}

func TestUpOnADockerProvider(t *testing.T) {
	rt, notes := daemonRuntime(t)
	reg := backends.NewRegistry()
	if err := reg.AddEngine(
		backends.Entry{Name: "compose", Sessions: []backends.SessionKind{backends.SessionDocker}},
	); err != nil {
		t.Fatal(err)
	}
	if err := rt.AddTo(t.Context(), reg); err != nil {
		t.Fatal(err)
	}
	resolve := func(src string) (*backends.Resolved, error) {
		f, err := backends.Decode("backends.yaml", []byte(src))
		if err != nil {
			return nil, err
		}
		return backends.Resolve(backends.Input{Project: f}, reg)
	}
	// The docker engine needs no cluster: line; the one docker provider is
	// chosen.
	r, err := resolve("defaults:\n  engine: compose\n")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if r.Provider.Value != "daemon" {
		t.Fatalf("provider %q, want daemon", r.Provider.Value)
	}
	env, err := rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "default"})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if _, ok := env.Session.(engine.DockerSession); !ok || engine.KindOf(env.Session) != engine.SessionDocker {
		t.Errorf("the session is %T, want a docker session", env.Session)
	}
	if err = env.Close(); err != nil {
		t.Fatal(err)
	}

	// An add-on the caller names cannot go on a docker session.
	_, err = rt.Up(t.Context(), runtime.Backend{
		Resolved: r, Name: "default", Addons: []runtime.AddonChoice{{Name: "note"}},
	})
	if err == nil || !strings.Contains(err.Error(), `add-on "note" needs a kubernetes cluster`) {
		t.Errorf("an add-on on a docker session: %v", err)
	}
	if len(*notes) != 0 {
		t.Errorf("the add-on ran: %q", *notes)
	}

	// Nor can the vcluster layer: Resolve refuses it, and so does Up for a
	// backend that was not resolved that way.
	var ske *backends.SessionKindError
	if _, err = resolve(
		"defaults:\n  engine: compose\n  cluster: { provider: daemon }\n  vcluster: {}\n",
	); !errors.As(
		err,
		&ske,
	) {
		t.Errorf("Resolve of a vcluster on a docker provider = %v, want a *backends.SessionKindError", err)
	}
	layered := *r
	layered.VCluster.Value = true
	_, err = rt.Up(t.Context(), runtime.Backend{Resolved: &layered, Name: "default"})
	if err == nil || !strings.Contains(err.Error(), "the vcluster layer needs a kubernetes host") {
		t.Errorf("Up of a vcluster on a docker provider: %v", err)
	}
}
