// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package runtime brings a resolved backend up: it opens the backend's
// cluster provider (compiled in, or a plugin it launches), layers a vcluster
// on it when the backend asks for one, and installs the add-ons the caller
// chose. Every tool that runs on a cluster from backends.yaml does this the
// same way through it.
//
// A caller resolves the backend with stack-spec first, applying the command
// line and environment overrides there (backends.Override); the runtime takes
// the result as it is and has no override API of its own.
package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/blairham/plugin-registry/launch"
	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	enginedial "github.com/blairham/stack-spec/plugin/dial"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/addons/prometheus"
	"github.com/blairham/cluster-providers/addons/standins"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/docker"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/kind"
	"github.com/blairham/cluster-providers/plugin/dial"
)

// Source finds a plugin's binary by its address, such as
// "cluster/provider/vcluster". plugin-registry's *host.Host is one: it
// resolves the address against the program's lock, verifies the artifact and
// returns the cached binary.
type Source interface {
	Plugin(ctx context.Context, address string) (string, error)
}

// The address types of the plugins the runtime launches.
const (
	ProviderType = "cluster/provider"
	AddonType    = "cluster/addon"
	EngineType   = "stack/engine"
)

// Options configure a [Runtime]. Nothing in them is read from the process:
// the caller passes its environment and directories in.
type Options struct {
	// Providers are the compiled-in cluster providers. Nil means kind,
	// existing and docker. Plugins the runtime launches are registered in it.
	Providers *cluster.Registry
	// Addons are the compiled-in add-ons. Nil means prometheus and
	// standins. Plugins the runtime launches are registered in it.
	Addons *addon.Registry
	// Plugins finds the binaries of providers and add-ons that are not
	// compiled in. Nil means compiled-in only.
	Plugins Source
	// Progress receives the progress of long operations. Optional.
	Progress cluster.ProgressFunc
	// Stderr receives the plugins' own stderr. Nil discards it.
	Stderr io.Writer
	// Tool names the program, in plugin errors: "kind-compose".
	Tool string
	// Owner marks what the runtime creates; required.
	Owner string
	// StateDir is where providers may keep files. Optional.
	StateDir string
	// SocketDir is where plugins' sockets are made. Optional.
	SocketDir string
	// Env is the whole environment of every child process: the plugins and
	// what providers start. The process's own is never inherited.
	Env []string
	// Engines are the compiled-in stack engines. Nil means none. Plugins
	// the runtime launches (stack/engine/<name>) are registered in it.
	Engines *engine.Registry
}

// Runtime brings backends up. It is safe for concurrent use; Close stops
// the plugins it launched.
type Runtime struct {
	providers *cluster.Registry
	addons    *addon.Registry
	engines   *engine.Registry
	mgr       *launch.Manager
	o         Options
	mu        sync.Mutex
}

// New returns a runtime.
func New(o Options) (*Runtime, error) {
	if o.Owner == "" {
		return nil, cluster.ErrNoOwner
	}
	rt := &Runtime{o: o, providers: o.Providers, addons: o.Addons, engines: o.Engines}
	if rt.engines == nil {
		rt.engines = engine.NewRegistry()
	}
	if rt.providers == nil {
		rt.providers = cluster.NewRegistry()
		for _, d := range []cluster.Driver{kind.Driver(), existing.Driver(), docker.Driver()} {
			if err := rt.providers.Register(d); err != nil {
				return nil, err
			}
		}
	}
	if rt.addons == nil {
		rt.addons = addon.NewRegistry()
		for _, d := range []addon.Driver{prometheus.Driver(), standins.Driver()} {
			if err := rt.addons.Register(d); err != nil {
				return nil, err
			}
		}
	}
	stderr := o.Stderr
	if stderr == nil {
		stderr = io.Discard
	}
	rt.mgr = launch.New(launch.Options{Host: o.Tool, Stderr: stderr, SocketDir: o.SocketDir, Env: o.Env})
	return rt, nil
}

// Close stops every plugin the runtime launched. Environments still open
// stop working.
func (rt *Runtime) Close() error {
	rt.mgr.Close()
	return nil
}

// Settings are what the runtime gives every provider and add-on.
func (rt *Runtime) Settings() cluster.Settings {
	return cluster.Settings{Owner: rt.o.Owner, StateDir: rt.o.StateDir, Env: rt.o.Env}
}

// Provider returns the named provider's driver: the compiled-in one, or
// else the plugin at cluster/provider/<name>, launched and registered on
// first use.
func (rt *Runtime) Provider(ctx context.Context, name string) (cluster.Driver, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if d, err := rt.providers.Driver(name); err == nil {
		return d, nil
	} else if rt.o.Plugins == nil {
		return nil, err
	}
	addr := ProviderType + "/" + name
	path, err := rt.o.Plugins.Plugin(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}
	d, err := dial.Provider(ctx, rt.mgr, launch.Spec{Path: path, Name: addr})
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}
	if d.Name() != name {
		return nil, fmt.Errorf("provider %q: the plugin at %s is %q", name, addr, d.Name())
	}
	if err := rt.providers.Register(d); err != nil {
		return nil, err
	}
	return d, nil
}

// Addon returns the named add-on's driver, as [Runtime.Provider] does, from
// cluster/addon/<name>.
func (rt *Runtime) Addon(ctx context.Context, name string) (addon.Driver, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if d, err := rt.addons.Driver(name); err == nil {
		return d, nil
	} else if rt.o.Plugins == nil {
		return nil, err
	}
	addr := AddonType + "/" + name
	path, err := rt.o.Plugins.Plugin(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("add-on %q: %w", name, err)
	}
	d, err := dial.Addon(ctx, rt.mgr, launch.Spec{Path: path, Name: addr})
	if err != nil {
		return nil, fmt.Errorf("add-on %q: %w", name, err)
	}
	if d.Name() != name {
		return nil, fmt.Errorf("add-on %q: the plugin at %s is %q", name, addr, d.Name())
	}
	if err := rt.addons.Register(d); err != nil {
		return nil, err
	}
	return d, nil
}

// Engine returns the named stack engine's driver, as [Runtime.Provider]
// does, from stack/engine/<name>. A plugin's driver reports the session
// kinds its engines run on (stack-spec's engine.SessionsOf) before one is
// opened.
func (rt *Runtime) Engine(ctx context.Context, name string) (engine.Driver, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if d, err := rt.engines.Driver(name); err == nil {
		return d, nil
	} else if rt.o.Plugins == nil {
		return nil, err
	}
	addr := EngineType + "/" + name
	path, err := rt.o.Plugins.Plugin(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("engine %q: %w", name, err)
	}
	d, err := enginedial.Engine(ctx, rt.mgr, launch.Spec{Path: path, Name: addr})
	if err != nil {
		return nil, fmt.Errorf("engine %q: %w", name, err)
	}
	if d.Name() != name {
		return nil, fmt.Errorf("engine %q: the plugin at %s is %q", name, addr, d.Name())
	}
	if err := rt.engines.Register(d); err != nil {
		return nil, err
	}
	return d, nil
}

// AddTo registers the runtime's providers, add-ons and engines with a
// stack-spec backends registry, so backends.yaml, flags and overrides are
// checked against them: the compiled-in ones, and the plugins named in
// plugins, launched to learn their options. Call it before
// backends.Resolve.
//
// A plugin is named by its provider name ("vcluster", which allows a
// backend's vcluster layer) or by its address: one whose type is
// cluster/addon ("cluster/addon/faults", optionally after a registry and
// namespace) is an add-on, one whose type is stack/engine an engine, and
// one whose type is cluster/provider a provider. The addresses of a
// backends file's plugins: can be passed as they are. An engine is
// registered with the session kinds it runs on, so a backend whose engine
// needs no Kubernetes cluster resolves without one.
func (rt *Runtime) AddTo(ctx context.Context, b *backends.Registry, plugins ...string) error {
	var errs []error
	for _, p := range plugins {
		var err error
		if name, ok := addressName(p, AddonType); ok {
			_, err = rt.Addon(ctx, name)
		} else if name, ok := addressName(p, EngineType); ok {
			_, err = rt.Engine(ctx, name)
		} else if name, ok := addressName(p, ProviderType); ok {
			_, err = rt.Provider(ctx, name)
		} else {
			_, err = rt.Provider(ctx, p)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	errs = append(errs, rt.providers.AddTo(b), rt.addons.AddTo(b))
	for _, name := range rt.engines.Names() {
		d, err := rt.engines.Driver(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var sessions []backends.SessionKind
		for _, k := range engine.SessionsOf(d) {
			sessions = append(sessions, backends.SessionKind(k))
		}
		e := backends.Entry{Name: name, Sessions: sessions}
		if d.Options() != nil { // an engine that takes no options has none in its entry
			e.Options = d.Options
		}
		errs = append(errs, b.AddEngine(e))
	}
	return errors.Join(errs...)
}

// addressName returns the plugin name of an address whose type is typ:
// "<typ>/<name>", or the same after a registry and namespace.
func addressName(address, typ string) (string, bool) {
	i := strings.LastIndex(address, typ+"/")
	if i < 0 || (i > 0 && address[i-1] != '/') {
		return "", false
	}
	name := address[i+len(typ)+1:]
	if name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return name, true
}
