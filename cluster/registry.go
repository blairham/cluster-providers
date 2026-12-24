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
	want := d.Options()
	switch {
	case options == nil:
		options = want
	case want == nil:
		return nil, &OptionsError{Provider: name, Problems: []string{"the provider takes no options"}}
	case reflect.TypeOf(options) != reflect.TypeOf(want):
		return nil, &OptionsError{Provider: name, Problems: []string{
			fmt.Sprintf("options are %T, want %T", options, want),
		}}
	}
	p, err := d.Open(ctx, options, s)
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
// names and options schemas. It adds every driver it can and reports every
// one it could not.
func (r *Registry) AddTo(b *backends.Registry) error {
	var errs []error
	for _, name := range r.Names() {
		d, err := r.Driver(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		e := backends.Entry{Name: name}
		if d.Options() != nil {
			e.Options = d.Options
		}
		if err := b.AddProvider(e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
