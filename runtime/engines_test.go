// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package runtime_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	engineserve "github.com/blairham/stack-spec/plugin/serve"

	"github.com/blairham/cluster-providers/runtime"
)

// dockerEngineDriver is the fake engine plugin "compose": it runs on docker
// sessions only and says so before it is opened.
type dockerEngineDriver struct{}

type composeOptions struct {
	Project string `yaml:"project"`
}

func (dockerEngineDriver) Name() string { return "compose" }
func (dockerEngineDriver) Options() any { return &composeOptions{} }
func (dockerEngineDriver) Sessions() []engine.SessionKind {
	return []engine.SessionKind{engine.SessionDocker}
}

func (dockerEngineDriver) Open(any) (engine.Engine, error) {
	return nil, engine.ErrNotFound // never opened by these tests
}

func serveEngine() { engineserve.Engine(dockerEngineDriver{}) }

// kubeEngineDriver is a compiled-in engine with no Sessions method.
type kubeEngineDriver struct{}

func (kubeEngineDriver) Name() string                    { return "rig" }
func (kubeEngineDriver) Options() any                    { return nil }
func (kubeEngineDriver) Open(any) (engine.Engine, error) { return nil, engine.ErrNotFound }

// TestEnginesFromPluginsAndCompiledIn: a compiled-in engine and an engine
// plugin are both registered with the backends registry, the plugin with
// the session kinds it reported, so a backend choosing it on the docker
// provider resolves with no Kubernetes cluster, and its options are
// checked against the plugin's schema.
func TestEnginesFromPluginsAndCompiledIn(t *testing.T) {
	f := newFixtureWith(t, []engine.Driver{kubeEngineDriver{}}, "compose")
	reg := backends.NewRegistry()
	if err := f.rt.AddTo(t.Context(), reg, "ghcr.io/example/stack/engine/compose"); err != nil {
		t.Fatalf("AddTo: %v", err)
	}
	if got := reg.Names(backends.KindEngine); !slices.Equal(got, []string{"compose", "rig"}) {
		t.Errorf("engines registered %v", got)
	}
	if !slices.Contains(f.links.asked, runtime.EngineType+"/compose") {
		t.Errorf("the source was asked for %v", f.links.asked)
	}
	d, err := f.rt.Engine(t.Context(), "compose")
	if err != nil {
		t.Fatal(err)
	}
	if got := engine.SessionsOf(d); !slices.Equal(got, []engine.SessionKind{engine.SessionDocker}) {
		t.Errorf("the plugin's session kinds %v", got)
	}
	file, err := backends.Decode(
		"backends.yaml",
		[]byte("defaults: { engine: compose, engineOptions: { project: shop } }\n"),
	)
	if err != nil {
		t.Fatal(err)
	}
	r, err := backends.Resolve(backends.Input{Project: file}, reg)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if r.Provider.Value != "docker" || r.Session.Value != backends.SessionDocker {
		t.Errorf("a docker-only engine resolved provider %q (%s sessions), want docker", r.Provider.Value, r.Session.Value)
	}
	bad, err := backends.Decode("backends.yaml", []byte("defaults: { engine: compose, engineOptions: { color: red } }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backends.Resolve(
		backends.Input{Project: bad},
		reg,
	); err == nil ||
		!strings.Contains(err.Error(), "color") {
		t.Errorf("an option the plugin does not know: %v", err)
	}
}

func TestEngineWithoutAPluginOrACompiledInOne(t *testing.T) {
	f := newFixtureWith(t, nil)
	if _, err := f.rt.Engine(t.Context(), "absent"); err == nil || !strings.Contains(err.Error(), `engine "absent"`) {
		t.Errorf("a missing engine: %v", err)
	}
}
