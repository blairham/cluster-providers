// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
)

// AddonHarness is what [Addon] needs from the add-on under test.
type AddonHarness struct {
	// Driver makes the add-on.
	Driver addon.Driver
	// Options are passed to Driver.Open. Nil uses Driver.Options().
	Options any
	// Session opens a session to the cluster the add-on is installed on.
	// The suite closes it.
	Session func(t *testing.T) cluster.Session
	// Settings are passed to Driver.Open.
	Settings cluster.Settings
	// Timeout bounds each step. Zero means ten minutes.
	Timeout time.Duration
}

// Addon runs the add-on suite as subtests of t, in order: the driver opens
// only with an owner; Install is idempotent and leaves the add-on installed
// and ready; Status reads it; outputs, when offered, are stable and carry
// the add-on's prefix; Uninstall removes it, and removing it again is not an
// error.
func Addon(t *testing.T, h AddonHarness) {
	t.Helper()
	if h.Driver == nil || h.Session == nil {
		t.Fatal("conformance: the add-on harness needs a driver and a session")
	}
	if h.Timeout == 0 {
		h.Timeout = 10 * time.Minute
	}
	r := &addonRun{h: h}
	steps := []struct {
		fn       func(*testing.T)
		name     string
		required bool
	}{
		{name: "Driver", fn: r.driver, required: true},
		{name: "Install", fn: r.install, required: true},
		{name: "Status", fn: r.status},
		{name: "Outputs", fn: r.outputs},
		{name: "Uninstall", fn: r.uninstall},
	}
	for _, s := range steps {
		if !t.Run(s.name, s.fn) && s.required {
			t.Fatalf("conformance: %s failed; the steps after it need it", s.name)
		}
	}
}

type addonRun struct {
	a addon.Addon
	h AddonHarness
}

func (r *addonRun) ctx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), r.h.Timeout)
	t.Cleanup(cancel)
	return ctx
}

func (r *addonRun) session(t *testing.T) cluster.Session {
	t.Helper()
	s := r.h.Session(t)
	t.Cleanup(func() { _ = s.Close() }) //nolint:errcheck // the steps report what matters
	return s
}

func (r *addonRun) driver(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx, d := r.ctx(t), r.h.Driver
	if d.Name() == "" {
		t.Fatal("the driver has no name")
	}
	if o := d.Options(); o != nil {
		v := reflect.ValueOf(o)
		if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
			t.Errorf("Options() is %T, want a pointer to a struct", o)
		} else if d.Options() == o {
			t.Error("Options() returns the same value twice, not a new one")
		}
	}
	if _, err := d.Open(ctx, d.Options(), cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("Open without an owner: %v, want ErrNoOwner", err)
	}
	reg := addon.NewRegistry()
	if err := reg.Register(d); err != nil {
		t.Fatalf("Register: %v", err)
	}
	a, err := reg.Open(ctx, d.Name(), r.h.Options, r.h.Settings)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r.a = a
}

func (r *addonRun) install(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx, s := r.ctx(t), r.session(t)
	for i := range 2 {
		st, err := r.a.Install(ctx, s)
		if err != nil {
			t.Fatalf("Install (call %d): %v", i+1, err)
		}
		if st == nil || !st.Installed || !st.Ready {
			t.Fatalf("Install (call %d) returned %+v, want installed and ready", i+1, st)
		}
	}
}

func (r *addonRun) status(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	st, err := r.a.Status(r.ctx(t), r.session(t))
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !st.Installed {
		t.Errorf("Status after Install: %+v, want installed", st)
	}
}

func (r *addonRun) outputs(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	o, ok := r.a.(addon.Outputter)
	if !ok {
		t.Skip("the add-on offers no outputs")
	}
	ctx := r.ctx(t)
	first, err := o.Outputs(ctx)
	if err != nil {
		t.Fatalf("Outputs: %v", err)
	}
	second, err := o.Outputs(ctx)
	if err != nil {
		t.Fatalf("Outputs again: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("Outputs changed between calls: %+v then %+v", first, second)
	}
	for name := range first.Values {
		if !strings.HasPrefix(name, first.Prefix) {
			t.Errorf("output %q does not start with the prefix %q", name, first.Prefix)
		}
	}
}

func (r *addonRun) uninstall(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx, s := r.ctx(t), r.session(t)
	for i := range 2 {
		if err := r.a.Uninstall(ctx, s); err != nil {
			t.Fatalf("Uninstall (call %d): %v", i+1, err)
		}
	}
	st, err := r.a.Status(ctx, s)
	if err != nil {
		t.Fatalf("Status after Uninstall: %v", err)
	}
	if st.Installed {
		t.Errorf("Status after Uninstall: %+v, want not installed", st)
	}
}
