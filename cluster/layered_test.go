// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster_test

import (
	"context"
	"errors"
	"testing"

	"github.com/blairham/stack-spec/backends"

	"github.com/blairham/cluster-providers/cluster"
)

// layeredDriver makes fakeProviders on a host, and refuses to open without
// one.
type layeredDriver struct {
	gotHost    cluster.Provider
	gotHostRef cluster.Ref
	fakeDriver
}

func (d *layeredDriver) Open(context.Context, any, cluster.Settings) (cluster.Provider, error) {
	return nil, &cluster.OptionsError{Provider: d.name, Problems: []string{"no host provider"}}
}

func (d *layeredDriver) OpenOn(
	ctx context.Context, host cluster.Provider, hostRef cluster.Ref, o any, s cluster.Settings,
) (cluster.Provider, error) {
	d.gotHost, d.gotHostRef = host, hostRef
	return d.fakeDriver.Open(ctx, o, s)
}

func TestOpenOnHandsTheHostToALayeredDriver(t *testing.T) {
	reg := cluster.NewRegistry()
	vc := &layeredDriver{fakeDriver: fakeDriver{name: "vcluster"}}
	if err := reg.Register(vc); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(&fakeDriver{name: "host"}); err != nil {
		t.Fatal(err)
	}
	host, err := reg.Open(t.Context(), "host", nil, owner)
	if err != nil {
		t.Fatal(err)
	}
	opts := &fakeOptions{Size: "s"}
	p, err := reg.OpenOn(t.Context(), "vcluster", host, cluster.Ref{Name: "base"}, opts, owner)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != "vcluster" {
		t.Errorf("opened %q", p.Name())
	}
	if vc.gotHost != host || vc.gotHostRef.Name != "base" || vc.gotOptions != opts || vc.gotSettings.Owner != owner.Owner {
		t.Errorf("driver got host %v ref %v options %v settings %v", vc.gotHost, vc.gotHostRef, vc.gotOptions, vc.gotSettings)
	}

	var oe *cluster.OptionsError
	if _, err := reg.Open(t.Context(), "vcluster", nil, owner); !errors.As(err, &oe) {
		t.Errorf("Open of a layered driver without a host: %v, want an options error", err)
	}
	if _, err := reg.OpenOn(t.Context(), "host", host, cluster.Ref{}, nil, owner); !errors.As(err, &oe) {
		t.Errorf("OpenOn of a driver that is not layered: %v, want an options error", err)
	}
	if _, err := reg.OpenOn(t.Context(), "vcluster", nil, cluster.Ref{}, nil, owner); !errors.As(err, &oe) {
		t.Errorf("OpenOn with no host: %v, want an options error", err)
	}
	if _, err := reg.OpenOn(
		t.Context(),
		"vcluster",
		host,
		cluster.Ref{},
		nil,
		cluster.Settings{},
	); !errors.Is(
		err,
		cluster.ErrNoOwner,
	) {
		t.Errorf("OpenOn with no owner: %v, want %v", err, cluster.ErrNoOwner)
	}
	if _, err := reg.OpenOn(t.Context(), "vcluster", host, cluster.Ref{}, &struct{}{}, owner); !errors.As(err, &oe) {
		t.Errorf("OpenOn with the wrong options type: %v, want an options error", err)
	}
	var ue *cluster.UnknownProviderError
	if _, err := reg.OpenOn(t.Context(), "missing", host, cluster.Ref{}, nil, owner); !errors.As(err, &ue) {
		t.Errorf("OpenOn of an unknown name: %v", err)
	}
}

func TestAddToRegistersTheVClusterLayer(t *testing.T) {
	reg := cluster.NewRegistry()
	for _, d := range []cluster.Driver{
		&fakeDriver{name: "kind"},
		&layeredDriver{fakeDriver: fakeDriver{name: cluster.VClusterLayer()}},
		&layeredDriver{fakeDriver: fakeDriver{name: "other-layer"}},
	} {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	b := backends.NewRegistry()
	if err := reg.AddTo(b); err != nil {
		t.Fatal(err)
	}
	if got := b.Names(backends.KindProvider); len(got) != 1 || got[0] != "kind" {
		t.Errorf("providers %v, want only kind: a layered driver is no backend's cluster", got)
	}
	if got := b.Names(backends.KindVCluster); len(got) != 1 || got[0] != "vcluster" {
		t.Errorf("vcluster layer %v, want vcluster", got)
	}
}
