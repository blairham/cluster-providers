// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaosmesh_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"go.yaml.in/yaml/v3"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/addons/chaosmesh"
	"github.com/blairham/cluster-providers/cluster"
)

func TestTheDriverOpensTheAddonUnderItsName(t *testing.T) {
	reg := addon.NewRegistry()
	if err := reg.Register(chaosmesh.Driver()); err != nil {
		t.Fatal(err)
	}
	a, err := reg.Open(t.Context(), "chaosmesh", &chaosmesh.Options{Namespace: "chaos"}, cluster.Settings{Owner: "test"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if a.Name() != "chaosmesh" {
		t.Errorf("Name() = %q, want chaosmesh", a.Name())
	}
}

func TestTheDriverChecksItsOptions(t *testing.T) {
	d := chaosmesh.Driver()
	_, err := d.Open(t.Context(), &chaosmesh.Options{Namespace: "Not A Label"}, cluster.Settings{Owner: "test"})
	var oe *cluster.OptionsError
	if !errors.As(err, &oe) {
		t.Errorf("Open with a bad namespace: %v, want an *OptionsError", err)
	}
	if _, err = d.Open(t.Context(), &chaosmesh.Options{}, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("Open without an owner: %v, want ErrNoOwner", err)
	}
}

func TestTheOptionsDecodeFromABackend(t *testing.T) {
	areg := addon.NewRegistry()
	if err := areg.Register(chaosmesh.Driver()); err != nil {
		t.Fatal(err)
	}
	if err := areg.AddTo(backends.NewRegistry()); err != nil {
		t.Fatalf("AddTo: %v", err)
	}
	o, ok := chaosmesh.Driver().Options().(*chaosmesh.Options)
	if !ok {
		t.Fatalf("Options() is %T", chaosmesh.Driver().Options())
	}
	dec := yaml.NewDecoder(
		strings.NewReader("namespace: chaos\nsocketPath: /run/k3s.sock\nnodes: [a, b]\nowner: someone\n"),
	)
	dec.KnownFields(true)
	if err := dec.Decode(o); err == nil {
		t.Error("an owner decoded from options: it is the settings', never the backend's")
	}
	*o = chaosmesh.Options{}
	dec = yaml.NewDecoder(strings.NewReader("namespace: chaos\nsocketPath: /run/k3s.sock\nnodes: [a, b]\n"))
	dec.KnownFields(true)
	if err := dec.Decode(o); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if o.Namespace != "chaos" || o.SocketPath != "/run/k3s.sock" || len(o.Nodes) != 2 {
		t.Errorf("decoded %+v", o)
	}
}
