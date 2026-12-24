// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"context"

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

// OwnerLabel returns the label key that carries an owner mark
// ([Settings.Owner]) on what a provider or add-on creates, wherever the
// thing it marks takes labels.
func OwnerLabel() string { return "app.kubernetes.io/managed-by" }

// Registry holds drivers by name. The zero value is not usable; call
// [NewRegistry]. A Registry is safe for concurrent use.
type Registry struct{}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{} }

// Register adds a driver. A nil driver, an empty name and a name already
// taken (a [*DuplicateError]) are errors.
func (r *Registry) Register(_ Driver) error { return unimplemented("Registry.Register") }

// Driver returns the driver registered under a name, or an
// [*UnknownProviderError] listing the registered names.
func (r *Registry) Driver(_ string) (Driver, error) {
	return nil, unimplemented("Registry.Driver")
}

// Open is Driver(name) followed by its Open. A provider whose Name differs
// from the name it was opened under is an error, so a backend record always
// names the provider that made the cluster.
func (r *Registry) Open(_ context.Context, _ string, _ any, _ Settings) (Provider, error) {
	return nil, unimplemented("Registry.Open")
}

// Names returns the registered names, sorted.
func (r *Registry) Names() []string { return nil }

// AddTo registers every driver with a stack-spec backends registry as a
// cluster provider, so backends.yaml and flags are checked against the same
// names and options schemas.
func (r *Registry) AddTo(_ *backends.Registry) error { return unimplemented("Registry.AddTo") }
