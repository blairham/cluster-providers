// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/blairham/stack-spec/backends"

	"github.com/blairham/cluster-providers/cluster"
)

// resolveVCluster decodes a backends.yaml through stack-spec, the way a CLI
// does, with the vcluster layer registered from a cluster registry, and
// returns the vcluster options it resolves to.
func resolveVCluster(t *testing.T, file string) (*cluster.Registry, any) {
	t.Helper()
	reg := cluster.NewRegistry()
	if err := reg.Register(Driver()); err != nil {
		t.Fatal(err)
	}
	b := backends.NewRegistry()
	if err := b.AddProvider(backends.Entry{Name: "host"}); err != nil {
		t.Fatal(err)
	}
	if err := b.AddEngine(backends.Entry{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddTo(b); err != nil {
		t.Fatal(err)
	}
	f, err := backends.Decode("backends.yaml", []byte(file))
	if err != nil {
		t.Fatal(err)
	}
	r, err := backends.Resolve(backends.Input{Project: f}, b)
	if err != nil {
		t.Fatal(err)
	}
	if !r.VCluster.Value {
		t.Fatal("the backend has no vcluster layer")
	}
	return reg, r.VClusterOptions.Value
}

func TestDriverOpensASlotExposureFromABackend(t *testing.T) {
	reg, opts := resolveVCluster(t, `
default: remote
backends:
  remote:
    cluster: {provider: host}
    engine: web
    vcluster:
      namespacePrefix: stack-
      timeout: 10m
      values: {sync: {toHost: {ingresses: {enabled: true}}}}
      exposure:
        type: slot
        slot:
          namespace: lb
          name: api
          size: 4
          duration: 1h
          address: "https://lb.example.dev:{port}"
          port: 6443
          nodePort: 30443
`)
	d, ok := opts.(*DriverOptions)
	if !ok {
		t.Fatalf("vcluster options are %T", opts)
	}
	o, err := d.Options()
	if err != nil {
		t.Fatal(err)
	}
	s, ok := o.Exposure.(slotExposure)
	if !ok {
		t.Fatalf("exposure %T, want the slot exposure", o.Exposure)
	}
	if s.pool.Namespace != "lb" || s.pool.Name != "api" || s.pool.Size != 4 || s.pool.Duration != time.Hour {
		t.Errorf("pool %+v", s.pool)
	}
	if got := s.address(2); got != "https://lb.example.dev:6445" {
		t.Errorf("slot 2's address %q", got)
	}
	if got := s.nodePort(2); got != 30445 {
		t.Errorf("slot 2's node port %d", got)
	}
	if o.NamespacePrefix != "stack-" || o.Timeout != 10*time.Minute || o.Values["sync"] == nil {
		t.Errorf("options %+v", o)
	}

	p, err := reg.OpenOn(
		t.Context(),
		"vcluster",
		&fakeHost{},
		cluster.Ref{Name: "base"},
		d,
		cluster.Settings{Owner: "test"},
	)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name() != Name() {
		t.Errorf("opened %q", p.Name())
	}
}

func TestDriverExposureDefaultsAndChoices(t *testing.T) {
	for _, c := range []struct {
		typ, want string
	}{
		{"", ExposurePortForward},
		{ExposurePortForward, ExposurePortForward},
		{ExposureLoadBalancer, ExposureLoadBalancer},
	} {
		o, err := DriverOptions{Exposure: ExposureOptions{Type: c.typ}}.Options()
		if err != nil {
			t.Fatalf("%q: %v", c.typ, err)
		}
		if o.Exposure.Name() != c.want {
			t.Errorf("type %q gave %q, want %q", c.typ, o.Exposure.Name(), c.want)
		}
	}
}

func TestDriverOptionsAreChecked(t *testing.T) {
	good := SlotOptions{
		Namespace: "lb", Name: "api", Size: 2, Address: "https://lb.example.dev:{port}", Port: 6443, NodePort: 30443,
	}
	if _, err := (DriverOptions{Exposure: ExposureOptions{Type: ExposureSlot, Slot: &good}}).Options(); err != nil {
		t.Fatalf("good slot options refused: %v", err)
	}
	with := func(f func(*SlotOptions)) *SlotOptions {
		s := good
		f(&s)
		return &s
	}
	for _, c := range []struct {
		name string
		exp  ExposureOptions
		want string
	}{
		{"unknown type", ExposureOptions{Type: "tunnel"}, "unknown exposure.type"},
		{"slot without settings", ExposureOptions{Type: ExposureSlot}, "exposure.slot is not set"},
		{"settings without slot", ExposureOptions{Slot: &good}, "exposure.type is"},
		{"no pool name", ExposureOptions{Type: ExposureSlot, Slot: with(func(s *SlotOptions) { s.Name = "" })}, "namespace and a name"},
		{"no size", ExposureOptions{Type: ExposureSlot, Slot: with(func(s *SlotOptions) { s.Size = 0 })}, "size"},
		{"node port low", ExposureOptions{Type: ExposureSlot, Slot: with(func(s *SlotOptions) { s.NodePort = 8080 })}, "nodePort"},
		{"node ports run out", ExposureOptions{Type: ExposureSlot, Slot: with(func(s *SlotOptions) { s.NodePort = 32767 })}, "nodePort"},
		{"no port for {port}", ExposureOptions{Type: ExposureSlot, Slot: with(func(s *SlotOptions) { s.Port = 0 })}, "port must"},
		{"plain http", ExposureOptions{Type: ExposureSlot, Slot: with(func(s *SlotOptions) { s.Address = "http://lb.example.dev" })}, "https URL"},
		{"no address", ExposureOptions{Type: ExposureSlot, Slot: with(func(s *SlotOptions) { s.Address = "" })}, "https URL"},
	} {
		_, err := DriverOptions{Exposure: c.exp}.Options()
		var oe *cluster.OptionsError
		if !errors.As(err, &oe) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an options error saying %q", c.name, err, c.want)
		}
	}
	if _, err := (DriverOptions{Timeout: -time.Second}).Options(); err == nil {
		t.Error("a negative timeout was accepted")
	}
}

func TestDriverOpensOnlyOnAHost(t *testing.T) {
	var oe *cluster.OptionsError
	if _, err := Driver().Open(t.Context(), &DriverOptions{}, cluster.Settings{Owner: "test"}); !errors.As(err, &oe) {
		t.Errorf("Open without a host: %v", err)
	}
	if _, err := Driver().OpenOn(t.Context(), &fakeHost{}, cluster.Ref{}, &Options{}, cluster.Settings{Owner: "test"}); !errors.As(
		err,
		&oe,
	) {
		t.Errorf("OpenOn with Options, not DriverOptions: %v", err)
	}
	if _, err := Driver().OpenOn(t.Context(), &fakeHost{}, cluster.Ref{}, &DriverOptions{}, cluster.Settings{}); !errors.Is(
		err,
		cluster.ErrNoOwner,
	) {
		t.Errorf("OpenOn without an owner: %v", err)
	}
}

func TestDriverOpensANodePortExposureInAnExactNamespaceFromABackend(t *testing.T) {
	_, opts := resolveVCluster(t, `
default: remote
backends:
  remote:
    cluster: {provider: host}
    engine: web
    vcluster:
      namespace: team-a
      exposure:
        type: node-port
        nodePort: 30443
        address: "127.0.0.1:41234"
`)
	d, ok := opts.(*DriverOptions)
	if !ok {
		t.Fatalf("vcluster options are %T", opts)
	}
	o, err := d.Options()
	if err != nil {
		t.Fatal(err)
	}
	e, ok := o.Exposure.(nodePortExposure)
	if !ok {
		t.Fatalf("exposure %T, want the node-port exposure", o.Exposure)
	}
	if e.nodePort != 30443 || e.address != "127.0.0.1:41234" || e.Name() != ExposureNodePort {
		t.Errorf("exposure %+v", e)
	}
	if o.Namespace != "team-a" || o.NamespacePrefix != "" {
		t.Errorf("options %+v", o)
	}
}

func TestDriverNodePortAndNamespaceOptionsAreChecked(t *testing.T) {
	good := ExposureOptions{Type: ExposureNodePort, NodePort: 30443, Address: "127.0.0.1:41234"}
	if _, err := (DriverOptions{Exposure: good}).Options(); err != nil {
		t.Fatalf("good node-port options refused: %v", err)
	}
	with := func(f func(*ExposureOptions)) ExposureOptions {
		e := good
		f(&e)
		return e
	}
	for _, c := range []struct {
		name string
		want string
		d    DriverOptions
	}{
		{"no node port", "exposure.nodePort is not set", DriverOptions{Exposure: with(func(e *ExposureOptions) { e.NodePort = 0 })}},
		{"no address", "exposure.address is not set", DriverOptions{Exposure: with(func(e *ExposureOptions) { e.Address = "" })}},
		{"node port low", "outside 30000 to 32767", DriverOptions{Exposure: with(func(e *ExposureOptions) { e.NodePort = 8443 })}},
		{"node port high", "outside 30000 to 32767", DriverOptions{Exposure: with(func(e *ExposureOptions) { e.NodePort = 32768 })}},
		{"address without port", "not host:port", DriverOptions{Exposure: with(func(e *ExposureOptions) { e.Address = "127.0.0.1" })}},
		{"address without host", "not host:port", DriverOptions{Exposure: with(func(e *ExposureOptions) { e.Address = ":41234" })}},
		{"address port zero", "not host:port", DriverOptions{Exposure: with(func(e *ExposureOptions) { e.Address = "127.0.0.1:0" })}},
		{"settings without node-port", "not \"node-port\"", DriverOptions{Exposure: with(func(e *ExposureOptions) { e.Type = "" })}},
		{"namespace and prefix", "namespace and namespacePrefix", DriverOptions{Namespace: "team-a", NamespacePrefix: "stack-"}},
	} {
		_, err := c.d.Options()
		var oe *cluster.OptionsError
		if !errors.As(err, &oe) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an options error saying %q", c.name, err, c.want)
		}
	}
	// Both missing are both reported.
	_, err := DriverOptions{Exposure: ExposureOptions{Type: ExposureNodePort}}.Options()
	if err == nil || !strings.Contains(err.Error(), "nodePort") || !strings.Contains(err.Error(), "address") {
		t.Errorf("neither set: %v, want both named", err)
	}
}
