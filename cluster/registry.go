// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
)

// Driver makes providers of one kind. A provider package exports a function
// returning its Driver; a program registers the drivers it ships with.
type Driver interface {
	// Name is the name to register under, such as "kind".
	Name() string
	// Options returns a new, zero options value: a pointer to a struct
	// with `yaml` tags, which stack-spec's backends package decodes
	// strictly, and `long` tags, which it binds to flags. Nil means the
	// provider takes no options.
	Options() any
	// Open makes a provider from options, a value Options returned and the
	// caller filled in (nil when Options returns nil). Bad options are an
	// [*OptionsError] listing every problem.
	Open(ctx context.Context, options any, s Settings) (Provider, error)
}

// LayeredDriver makes providers of clusters that run inside a host cluster,
// such as virtual clusters. Its Open, without a host, is an [*OptionsError];
// OpenOn makes a provider whose clusters live on the cluster hostRef of
// host. The host provider is used to open sessions to the host and to grant
// roles on it, never to create or delete the host cluster.
type LayeredDriver interface {
	Driver
	OpenOn(ctx context.Context, host Provider, hostRef Ref, options any, s Settings) (Provider, error)
}

// KindedDriver is a [Driver] whose providers make sessions of a kind other
// than Kubernetes, such as docker sessions. Its sessions are
// [engine.KindedSession]s of that kind, and for [engine.SessionDocker]
// [engine.DockerSession]s, whose Kubeconfig returns
// [engine.ErrNotKubernetes]. A driver that is not one makes Kubernetes
// sessions.
type KindedDriver interface {
	Driver
	SessionKind() engine.SessionKind
}

// SessionKindOf is the kind of session d's providers make:
// [KindedDriver.SessionKind], or [engine.SessionKubernetes].
func SessionKindOf(d Driver) engine.SessionKind {
	if k, ok := d.(KindedDriver); ok && k.SessionKind() != "" {
		return k.SessionKind()
	}
	return engine.SessionKubernetes
}

// Settings are what every provider is given besides its own options: the
// parts of the process a library may not reach for itself.
type Settings struct {
	// Owner marks what this caller creates, and is what [Provider.Delete]
	// checks before deleting. It is required: a provider refuses to open
	// without it ([ErrNoOwner]).
	Owner string
	// StateDir is a directory the provider may keep files in, such as a
	// kubeconfig it writes. Empty means the provider keeps none and
	// refuses what needs one.
	StateDir string
	// Env is the whole environment of any child process the provider
	// starts, as "KEY=value". Nil means an empty environment; the
	// process's own is never inherited.
	Env []string
}

// Validate reports a missing owner as [ErrNoOwner]. A driver calls it first
// in Open.
func (s Settings) Validate() error {
	if s.Owner == "" {
		return ErrNoOwner
	}
	return nil
}

// OwnerLabel returns the label key that carries an owner mark
// ([Settings.Owner]) on what a provider or add-on creates, wherever the
// thing it marks takes labels.
func OwnerLabel() string { return "app.kubernetes.io/managed-by" }

// VClusterLayer returns the name of the layered driver that serves a
// backend's `vcluster:` layer.
func VClusterLayer() string { return "vcluster" }

// Registry holds drivers by name. The zero value is not usable; call
// [NewRegistry]. A Registry is safe for concurrent use.
type Registry struct {
	drivers map[string]Driver
	mu      sync.RWMutex
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{drivers: map[string]Driver{}} }

// errNilDriver and errNoName are Register's refusals.
const (
	errNilDriver Error = "cluster: a nil driver cannot be registered"
	errNoName    Error = "cluster: a driver with no name cannot be registered"
)

// Register adds a driver. A nil driver, an empty name and a name already
// taken (a [*DuplicateError]) are errors.
func (r *Registry) Register(d Driver) error {
	if d == nil || (reflect.ValueOf(d).Kind() == reflect.Pointer && reflect.ValueOf(d).IsNil()) {
		return errNilDriver
	}
	name := d.Name()
	if name == "" {
		return errNoName
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.drivers[name]; ok {
		return &DuplicateError{Name: name}
	}
	r.drivers[name] = d
	return nil
}

// Driver returns the driver registered under a name, or an
// [*UnknownProviderError] listing the registered names.
func (r *Registry) Driver(name string) (Driver, error) {
	r.mu.RLock()
	d, ok := r.drivers[name]
	r.mu.RUnlock()
	if !ok {
		return nil, &UnknownProviderError{Name: name, Known: r.Names()}
	}
	return d, nil
}

// Open is Driver(name) followed by its Open. Nil options mean the driver's
// zero options; options of another type than the driver's are an
// [*OptionsError]. Settings without an owner are [ErrNoOwner]. A provider
// whose Name differs from the name it was opened under is an error, so a
// backend record always names the provider that made the cluster.
func (r *Registry) Open(ctx context.Context, name string, options any, s Settings) (Provider, error) {
	d, err := r.Driver(name)
	if err != nil {
		return nil, err
	}
	if verr := s.Validate(); verr != nil {
		return nil, fmt.Errorf("cluster provider %q: %w", name, verr)
	}
	options, err = checkOptions(name, d.Options(), options)
	if err != nil {
		return nil, err
	}
	return opened(name)(d.Open(ctx, options, s))
}

// OpenOn is Open for a [LayeredDriver]: it opens the provider registered
// under name on the cluster hostRef of host. A driver that is not layered,
// and a nil host, are [*OptionsError]s.
func (r *Registry) OpenOn(
	ctx context.Context, name string, host Provider, hostRef Ref, options any, s Settings,
) (Provider, error) {
	d, err := r.Driver(name)
	if err != nil {
		return nil, err
	}
	ld, ok := d.(LayeredDriver)
	if !ok {
		return nil, &OptionsError{Provider: name, Problems: []string{"the provider is not layered on a host"}}
	}
	if host == nil || (reflect.ValueOf(host).Kind() == reflect.Pointer && reflect.ValueOf(host).IsNil()) {
		return nil, &OptionsError{Provider: name, Problems: []string{"no host provider"}}
	}
	if verr := s.Validate(); verr != nil {
		return nil, fmt.Errorf("cluster provider %q: %w", name, verr)
	}
	options, err = checkOptions(name, d.Options(), options)
	if err != nil {
		return nil, err
	}
	return opened(name)(ld.OpenOn(ctx, host, hostRef, options, s))
}

// checkOptions returns the options to open with: want when options is nil,
// otherwise options, which must be of want's type.
func checkOptions(name string, want, options any) (any, error) {
	switch {
	case options == nil:
		return want, nil
	case want == nil:
		return nil, &OptionsError{Provider: name, Problems: []string{"the provider takes no options"}}
	case reflect.TypeOf(options) != reflect.TypeOf(want):
		return nil, &OptionsError{Provider: name, Problems: []string{
			fmt.Sprintf("options are %T, want %T", options, want),
		}}
	}
	return options, nil
}

// opened checks what a driver's Open returned for the provider name.
func opened(name string) func(Provider, error) (Provider, error) {
	return func(p Provider, err error) (Provider, error) {
		if err != nil {
			return nil, fmt.Errorf("cluster provider %q: %w", name, err)
		}
		if p == nil {
			return nil, fmt.Errorf("cluster provider %q: driver returned no provider", name)
		}
		if got := p.Name(); got != name {
			return nil, fmt.Errorf("cluster provider %q: driver returned a provider named %q", name, got)
		}
		return p, nil
	}
}

// Names returns the registered names, sorted.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	names := make([]string, 0, len(r.drivers))
	for n := range r.drivers {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// AddTo registers every driver with a stack-spec backends registry as a
// cluster provider, so backends.yaml and flags are checked against the same
// names and options schemas. A [LayeredDriver] is not a backend's cluster
// provider: the one named "vcluster" is registered as the options of the
// backend's vcluster layer, and any other is left out. A [KindedDriver]'s
// entry names its session kind, so Resolve refuses an engine or a vcluster
// layer that cannot use its sessions. It adds every driver
// it can and reports every one it could not.
func (r *Registry) AddTo(b *backends.Registry) error {
	var errs []error
	for _, name := range r.Names() {
		d, err := r.Driver(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		e := backends.Entry{Name: name}
		if k := SessionKindOf(d); k != engine.SessionKubernetes {
			e.Session = backends.SessionKind(k)
		}
		if d.Options() != nil {
			e.Options = d.Options
		}
		add := b.AddProvider
		if _, layered := d.(LayeredDriver); layered {
			if name != VClusterLayer() {
				continue
			}
			add = b.AddVCluster
		}
		if err := add(e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
