// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addon_test

import (
	"context"
	"errors"
	"testing"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/addons/prometheus"
	"github.com/blairham/cluster-providers/addons/standins"
	"github.com/blairham/cluster-providers/cluster"
)

type fakeOptions struct {
	Size string `yaml:"size"`
}

type fakeDriver struct {
	gotOptions  any
	name        string
	addonName   string
	gotSettings cluster.Settings
	noOptions   bool
}

func (d *fakeDriver) Name() string { return d.name }

func (d *fakeDriver) Options() any {
	if d.noOptions {
		return nil
	}
	return &fakeOptions{}
}

func (d *fakeDriver) Open(_ context.Context, o any, s cluster.Settings) (addon.Addon, error) {
	d.gotOptions, d.gotSettings = o, s
	n := d.addonName
	if n == "" {
		n = d.name
	}
	return fakeAddon{name: n}, nil
}

type fakeAddon struct{ name string }

func (a fakeAddon) Name() string { return a.name }

func (fakeAddon) Install(context.Context, cluster.Session) (*addon.Status, error) {
	return &addon.Status{}, nil
}

func (fakeAddon) Status(context.Context, cluster.Session) (*addon.Status, error) {
	return &addon.Status{}, nil
}

func (fakeAddon) Uninstall(context.Context, cluster.Session) error { return nil }

var owner = cluster.Settings{Owner: "test"}

func TestRegistryOpensByName(t *testing.T) {
	reg := addon.NewRegistry()
	d := &fakeDriver{name: "metrics"}
	if err := reg.Register(d); err != nil {
		t.Fatal(err)
	}
	a, err := reg.Open(t.Context(), "metrics", nil, owner)
	if err != nil {
		t.Fatal(err)
	}
	if a.Name() != "metrics" {
		t.Errorf("opened %q", a.Name())
	}
	if _, ok := d.gotOptions.(*fakeOptions); !ok || d.gotSettings.Owner != owner.Owner {
		t.Errorf("driver got options %#v settings %v: want zero options and the owner", d.gotOptions, d.gotSettings)
	}
}

func TestRegistryRefusals(t *testing.T) {
	reg := addon.NewRegistry()
	if err := reg.Register(nil); err == nil {
		t.Error("a nil driver was registered")
	}
	var nilDriver *fakeDriver
	if err := reg.Register(nilDriver); err == nil {
		t.Error("a typed nil driver was registered")
	}
	if err := reg.Register(&fakeDriver{}); err == nil {
		t.Error("a driver with no name was registered")
	}
	for _, d := range []addon.Driver{
		&fakeDriver{name: "a"},
		&fakeDriver{name: "plain", noOptions: true},
		&fakeDriver{name: "liar", addonName: "other"},
	} {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	var dup *addon.DuplicateError
	if err := reg.Register(&fakeDriver{name: "a"}); !errors.As(err, &dup) {
		t.Errorf("duplicate: %v", err)
	}
	var unknown *addon.UnknownError
	if _, err := reg.Open(t.Context(), "missing", nil, owner); !errors.As(err, &unknown) || len(unknown.Known) != 3 {
		t.Errorf("unknown: %v", err)
	}
	if _, err := reg.Open(t.Context(), "a", nil, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v", err)
	}
	var oe *cluster.OptionsError
	if _, err := reg.Open(t.Context(), "a", &struct{}{}, owner); !errors.As(err, &oe) {
		t.Errorf("wrong options type: %v", err)
	}
	if _, err := reg.Open(t.Context(), "plain", &fakeOptions{}, owner); !errors.As(err, &oe) {
		t.Errorf("options for an add-on that takes none: %v", err)
	}
	if _, err := reg.Open(t.Context(), "liar", nil, owner); err == nil {
		t.Error("an add-on named differently from its driver was opened")
	}
}

func TestBuiltInAddOnsHaveDrivers(t *testing.T) {
	reg := addon.NewRegistry()
	for _, d := range []addon.Driver{prometheus.Driver(), standins.Driver()} {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
		a, err := reg.Open(t.Context(), d.Name(), nil, owner)
		if err != nil {
			t.Fatalf("%s: %v", d.Name(), err)
		}
		if a.Name() != d.Name() {
			t.Errorf("%s opened an add-on named %q", d.Name(), a.Name())
		}
		if _, err := d.Open(t.Context(), d.Options(), cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
			t.Errorf("%s opened without an owner: %v", d.Name(), err)
		}
	}
	if prometheus.Name() != "prometheus" || standins.Name() != "standins" {
		t.Errorf("names %q %q", prometheus.Name(), standins.Name())
	}
}
