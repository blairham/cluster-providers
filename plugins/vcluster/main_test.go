// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"io"
	"os"
	"testing"

	"github.com/blairham/plugin-registry/launch"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin/dial"
	"github.com/blairham/cluster-providers/plugin/serve"
)

// TestMain is the plugin when a test launches this binary as one.
func TestMain(m *testing.M) {
	if serve.Launched() {
		main()
		return
	}
	os.Exit(m.Run())
}

// TestThePluginServesItsDriver launches this test binary as the plugin and
// dials it, as a host would.
func TestThePluginServesItsDriver(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", "")
	m := launch.New(launch.Options{Host: "plugin-test", Stderr: io.Discard})
	t.Cleanup(m.Close)
	d, err := dial.Provider(t.Context(), m, launch.Spec{Path: os.Args[0], Name: "cluster/provider/vcluster"})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if d.Name() != "vcluster" {
		t.Errorf("Name() = %q, want %q", d.Name(), "vcluster")
	}
	if d.Options() == nil {
		t.Error("the plugin reports no options schema")
	}
	if _, layered := d.(cluster.LayeredDriver); !layered {
		t.Error("vcluster is not served as a layered driver")
	}
	if _, err = d.Open(t.Context(), nil, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("Open without an owner: %v, want ErrNoOwner across the wire", err)
	}
}
