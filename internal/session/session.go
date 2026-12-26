// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package session is the cluster.Session the providers in this module share:
// a kubeconfig for one context, the cluster's identity and capabilities, an
// optional host, and whatever must be released when it closes.
package session

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
)

// Session is a cluster.Session. Make one with [New].
type Session struct {
	host       cluster.Session
	names      cluster.NameMap
	closeErr   error
	cl         engine.Cluster
	kubeconfig []byte
	mint       func(context.Context) ([]byte, error)
	closers    []func() error
	caps       cluster.Capabilities
	once       sync.Once
}

// Option configures a Session.
type Option func(*Session)

// WithHost makes the session layered on host, which it then owns.
func WithHost(host cluster.Session, names cluster.NameMap) Option {
	return func(s *Session) { s.host, s.names = host, names }
}

// WithKubeconfigFunc makes each Kubeconfig call mint a new kubeconfig with
// mint, in place of the one New was given: for a cluster whose credentials
// expire, such as a short-lived token.
func WithKubeconfigFunc(mint func(context.Context) ([]byte, error)) Option {
	return func(s *Session) { s.mint = mint }
}

// WithCloser adds something to release on Close, released in reverse order.
func WithCloser(f func() error) Option {
	return func(s *Session) { s.closers = append(s.closers, f) }
}

// New returns a session for cl, handing out a copy of kubeconfig.
func New(cl engine.Cluster, kubeconfig []byte, caps cluster.Capabilities, opts ...Option) *Session {
	s := &Session{cl: cl, kubeconfig: slices.Clone(kubeconfig), caps: caps}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Cluster identifies the cluster.
func (s *Session) Cluster() engine.Cluster { return s.cl }

// Kubeconfig returns a copy of the session's kubeconfig.
func (s *Session) Kubeconfig(ctx context.Context) ([]byte, error) {
	if s.mint != nil {
		return s.mint(ctx)
	}
	return slices.Clone(s.kubeconfig), nil
}

// Capabilities are what the cluster offers.
func (s *Session) Capabilities() cluster.Capabilities { return s.caps }

// Host returns the host session of a layered cluster.
func (s *Session) Host() (cluster.Session, bool) { return s.host, s.host != nil }

// Names maps this cluster's objects to the host's; nil when not layered.
func (s *Session) Names() cluster.NameMap { return s.names }

// Close releases what the session holds, then its host. Later calls return
// the first call's result.
func (s *Session) Close() error {
	s.once.Do(func() {
		var errs []error
		for i := len(s.closers) - 1; i >= 0; i-- {
			errs = append(errs, s.closers[i]())
		}
		if s.host != nil {
			errs = append(errs, s.host.Close())
		}
		s.closeErr = errors.Join(errs...)
	})
	return s.closeErr
}
