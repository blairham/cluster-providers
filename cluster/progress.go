// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import "context"

// Op is a long operation that reports progress.
type Op string

// The operations that report progress: a provider's Ensure and Delete, and
// an add-on's Install and Uninstall.
const (
	OpEnsure    Op = "ensure"
	OpDelete    Op = "delete"
	OpInstall   Op = "install"
	OpUninstall Op = "uninstall"
)

// Event is one step of a long operation, for a person to follow. Events are
// informational: an operation's outcome is its return value, never an
// event.
type Event struct {
	// Source is the provider or add-on reporting, such as "kind".
	Source string
	// Op is the operation the step belongs to.
	Op Op
	// Step names the step, stable across runs, such as "create-node-group",
	// so a caller can group a step's start with its end. It may be empty.
	Step string
	// Message says what is happening, such as "creating node group web".
	Message string
	// Done is true when the step has finished, and false when it starts or
	// is still running.
	Done bool
}

// ProgressFunc receives events. It is called from the goroutine doing the
// work, so it should return quickly and must be safe for concurrent use
// when the caller runs operations concurrently.
type ProgressFunc func(Event)

// progressKey is the context key of the progress function.
type progressKey struct{}

// WithProgress returns a context whose long operations report their events
// to f. A nil f reports nowhere.
func WithProgress(ctx context.Context, f ProgressFunc) context.Context {
	return context.WithValue(ctx, progressKey{}, f)
}

// Report sends e to the context's progress function, if it has one. A
// provider or add-on calls it during a long operation; without a function
// in the context it does nothing.
func Report(ctx context.Context, e Event) {
	if f, ok := ctx.Value(progressKey{}).(ProgressFunc); ok && f != nil {
		f(e)
	}
}
