// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/blairham/stack-spec/backends"

	"github.com/blairham/cluster-providers/cluster"
)

// Driver makes add-ons of one kind from options, the way a
// [cluster.Driver] makes providers. An add-on package exports a function
// returning its Driver; a program registers the drivers it ships with.
type Driver interface {
	// Name is the name to register under, such as "prometheus".
	Name() string
	// Options returns a new, zero options value: a pointer to a struct
	// with `yaml` tags. Nil means the add-on takes no options.
	Options() any
	// Open makes an add-on from options, a value Options returned and the
	// caller filled in (nil when Options returns nil). Its owner is
	// s.Owner, which everything it creates carries. Bad options are a
	// [*cluster.OptionsError] listing every problem.
	Open(ctx context.Context, options any, s cluster.Settings) (Addon, error)
}

// UnknownError means no add-on driver is registered under Name.
type UnknownError struct {
	Name  string
	Known []string
}

func (e *UnknownError) Error() string {
	if len(e.Known) == 0 {
		return fmt.Sprintf("unknown add-on %q (none is registered)", e.Name)
	}
	return fmt.Sprintf("unknown add-on %q (registered: %s)", e.Name, strings.Join(e.Known, ", "))
}

// DuplicateError means an add-on name is already registered.
type DuplicateError struct {
	Name string
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("add-on %q is already registered", e.Name)
}

// Registry holds add-on drivers by name. The zero value is not usable; call
// [NewRegistry]. A Registry is safe for concurrent use.
type Registry struct {
	drivers map[string]Driver
	mu      sync.RWMutex
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{drivers: map[string]Driver{}} }

// errNilDriver and errNoName are Register's refusals.
const (
	errNilDriver cluster.Error = "addon: a nil driver cannot be registered"
	errNoName    cluster.Error = "addon: a driver with no name cannot be registered"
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
// [*UnknownError] listing the registered names.
func (r *Registry) Driver(name string) (Driver, error) {
	r.mu.RLock()
	d, ok := r.drivers[name]
	r.mu.RUnlock()
	if !ok {
		return nil, &UnknownError{Name: name, Known: r.Names()}
	}
	return d, nil
}

// Open is Driver(name) followed by its Open. Nil options mean the driver's
// zero options; options of another type than the driver's are a
// [*cluster.OptionsError]. Settings without an owner are
// [cluster.ErrNoOwner]. An add-on whose Name differs from the name it was
// opened under is an error.
func (r *Registry) Open(ctx context.Context, name string, options any, s cluster.Settings) (Addon, error) {
	d, err := r.Driver(name)
	if err != nil {
		return nil, err
	}
	if verr := s.Validate(); verr != nil {
		return nil, fmt.Errorf("add-on %q: %w", name, verr)
	}
	want := d.Options()
	switch {
	case options == nil:
		options = want
	case want == nil:
		return nil, &cluster.OptionsError{Provider: name, Problems: []string{"the add-on takes no options"}}
	case reflect.TypeOf(options) != reflect.TypeOf(want):
		return nil, &cluster.OptionsError{Provider: name, Problems: []string{
			fmt.Sprintf("options are %T, want %T", options, want),
		}}
	}
	a, err := d.Open(ctx, options, s)
	if err != nil {
		return nil, fmt.Errorf("add-on %q: %w", name, err)
	}
	if a == nil {
		return nil, fmt.Errorf("add-on %q: driver returned no add-on", name)
	}
	if got := a.Name(); got != name {
		return nil, fmt.Errorf("add-on %q: driver returned an add-on named %q", name, got)
	}
	return a, nil
}

// AddTo registers every driver with a stack-spec backends registry as an
// add-on, so a backend's addons: list, --addon and the addons.<name>.<key>
// overrides are checked against the same names and options schemas. It
// adds every driver it can and reports every one it could not.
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
		if err := b.AddAddon(e); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
