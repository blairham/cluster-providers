// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/kind"
)

// A cluster session is an engine session, so any stack-spec engine can be
// handed one.
var _ engine.Session = cluster.Session(nil)

func TestTypedErrorsMatchTheirSentinels(t *testing.T) {
	cases := []struct {
		err      error
		sentinel cluster.Error
	}{
		{&cluster.NotFoundError{Provider: "p", Ref: cluster.Ref{Name: "a"}}, cluster.ErrNotFound},
		{&cluster.NotOwnedError{Provider: "p", Ref: cluster.Ref{Name: "a"}}, cluster.ErrNotOwned},
		{&cluster.UnsupportedError{Provider: "p", Op: "create"}, cluster.ErrUnsupported},
		{&cluster.InsecureError{Provider: "p"}, cluster.ErrInsecure},
	}
	for _, c := range cases {
		if !errors.Is(c.err, c.sentinel) {
			t.Errorf("%T does not match %q", c.err, c.sentinel)
		}
		if errors.Is(c.err, cluster.ErrNoOwner) {
			t.Errorf("%T matches an unrelated sentinel", c.err)
		}
	}
}

func TestDriversHandOutFreshOptions(t *testing.T) {
	for _, d := range []cluster.Driver{existing.Driver(), kind.Driver()} {
		a, b := d.Options(), d.Options()
		if reflect.ValueOf(a).Kind() != reflect.Pointer || reflect.ValueOf(a).Elem().Kind() != reflect.Struct {
			t.Errorf("%s: options are %T, not a pointer to a struct", d.Name(), a)
		}
		if reflect.ValueOf(a).Pointer() == reflect.ValueOf(b).Pointer() {
			t.Errorf("%s: two calls returned the same options value", d.Name())
		}
	}
}
