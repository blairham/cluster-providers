// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
)

type fakeOptions struct {
	Size string `yaml:"size" long:"size" description:"size"`
}

// fakeDriver makes fakeProviders. name is what it registers under; provName
// is what the provider it opens calls itself.
type fakeDriver struct {
	gotOptions  any
	name        string
	provName    string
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

func (d *fakeDriver) Open(_ context.Context, o any, s cluster.Settings) (cluster.Provider, error) {
	d.gotOptions, d.gotSettings = o, s
	n := d.provName
	if n == "" {
		n = d.name
	}
	return fakeProvider{NoGrants: cluster.NoGrants{Provider: n}, name: n}, nil
}

type fakeProvider struct {
	cluster.NoGrants
	name string
}

func (p fakeProvider) Name() string { return p.name }

// errFake is what the fake provider's cluster methods return: the registry
// tests never call them.
const errFake cluster.Error = "fake provider"

func (fakeProvider) Lookup(context.Context, cluster.Ref) (*cluster.Info, error) { return nil, errFake }

func (fakeProvider) Ensure(context.Context, cluster.Request) (*cluster.Info, error) {
	return nil, errFake
}

func (fakeProvider) Delete(context.Context, cluster.Ref) error { return errFake }

func (fakeProvider) Open(context.Context, cluster.Ref) (cluster.Session, error) { return nil, errFake }

func (fakeProvider) Describe(context.Context, cluster.Ref) (*cluster.Description, error) {
	return nil, errFake
}

var owner = cluster.Settings{Owner: "test"}

func TestRegisterRefusesNilEmptyAndDuplicate(t *testing.T) {
	reg := cluster.NewRegistry()
	if err := reg.Register(nil); err == nil {
		t.Error("a nil driver was registered")
	}
	var typedNil *fakeDriver
	if err := reg.Register(typedNil); err == nil {
		t.Error("a typed nil driver was registered")
	}
	if err := reg.Register(&fakeDriver{}); err == nil {
		t.Error("a driver with no name was registered")
	}
	if err := reg.Register(&fakeDriver{name: "a"}); err != nil {
		t.Fatal(err)
	}
	var dup *cluster.DuplicateError
	if err := reg.Register(&fakeDriver{name: "a"}); !errors.As(err, &dup) || dup.Name != "a" {
		t.Errorf("registering a twice: %v, want a *DuplicateError for a", err)
	}
}

func TestUnknownNameListsTheRegisteredOnes(t *testing.T) {
	reg := cluster.NewRegistry()
	for _, n := range []string{"kind", "existing"} {
		if err := reg.Register(&fakeDriver{name: n}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := reg.Open(t.Context(), "k3d", nil, owner)
	var unknown *cluster.UnknownProviderError
	if !errors.As(err, &unknown) {
		t.Fatalf("got %v, want an *UnknownProviderError", err)
	}
	if got := strings.Join(unknown.Known, ","); got != "existing,kind" {
		t.Errorf("Known = %q, want the registered names, sorted", got)
	}
	if !strings.Contains(err.Error(), "existing, kind") {
		t.Errorf("message %q does not list the registered names", err)
	}
}

func TestOpenFillsDefaultsAndChecksOptionsAndOwner(t *testing.T) {
	d := &fakeDriver{name: "a"}
	reg := cluster.NewRegistry()
	if err := reg.Register(d); err != nil {
		t.Fatal(err)
	}

	if _, err := reg.Open(t.Context(), "a", nil, owner); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.gotOptions.(*fakeOptions); !ok {
		t.Errorf("nil options reached the driver as %T, want its zero *fakeOptions", d.gotOptions)
	}
	if d.gotSettings.Owner != "test" {
		t.Errorf("settings reached the driver as %+v", d.gotSettings)
	}

	var bad *cluster.OptionsError
	if _, err := reg.Open(t.Context(), "a", &struct{}{}, owner); !errors.As(err, &bad) {
		t.Errorf("options of the wrong type: %v, want an *OptionsError", err)
	}
	if _, err := reg.Open(t.Context(), "a", nil, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v, want ErrNoOwner", err)
	}
}

func TestOpenRefusesOptionsForAProviderThatTakesNone(t *testing.T) {
	reg := cluster.NewRegistry()
	if err := reg.Register(&fakeDriver{name: "a", noOptions: true}); err != nil {
		t.Fatal(err)
	}
	var bad *cluster.OptionsError
	if _, err := reg.Open(t.Context(), "a", &fakeOptions{}, owner); !errors.As(err, &bad) {
		t.Errorf("got %v, want an *OptionsError", err)
	}
	if _, err := reg.Open(t.Context(), "a", nil, owner); err != nil {
		t.Errorf("no options: %v", err)
	}
}

func TestOpenRefusesAProviderNamedOtherwise(t *testing.T) {
	reg := cluster.NewRegistry()
	if err := reg.Register(&fakeDriver{name: "a", provName: "b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Open(t.Context(), "a", nil, owner); err == nil {
		t.Error("a provider named b was returned for a")
	}
}

func TestAddToChecksBackendsAgainstTheSameNamesAndOptions(t *testing.T) {
	reg := cluster.NewRegistry()
	for _, d := range []*fakeDriver{{name: "a"}, {name: "plain", noOptions: true}} {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	br := backends.NewRegistry()
	if err := br.AddEngine(backends.Entry{Name: "e"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddTo(br); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(br.Names(backends.KindProvider), ","); got != "a,plain" {
		t.Fatalf("backends providers = %q", got)
	}

	resolve := func(yaml string) error {
		f, err := backends.Decode("backends.yaml", []byte(yaml))
		if err != nil {
			return err
		}
		_, err = backends.Resolve(backends.Input{Project: f}, br)
		return err
	}
	if err := resolve(
		"backends:\n  x: { engine: e, cluster: { provider: a, options: { size: big } } }\ndefault: x\n",
	); err != nil {
		t.Errorf("a known option was refused: %v", err)
	}
	if err := resolve(
		"backends:\n  x: { engine: e, cluster: { provider: a, options: { flavor: big } } }\ndefault: x\n",
	); err == nil {
		t.Error("an unknown option was accepted")
	}
	if err := resolve("backends:\n  x: { engine: e, cluster: { provider: nope } }\ndefault: x\n"); err == nil {
		t.Error("an unregistered provider was accepted")
	}

	// Adding the same names again reports every clash.
	if err := reg.AddTo(br); err == nil {
		t.Error("adding the same drivers twice reported nothing")
	}
}

// dockerDriver is a fakeDriver whose providers make docker sessions.
type dockerDriver struct{ *fakeDriver }

func (dockerDriver) SessionKind() engine.SessionKind { return engine.SessionDocker }

func TestAddToNamesTheSessionKind(t *testing.T) {
	reg := cluster.NewRegistry()
	plain := &fakeDriver{name: "kube", noOptions: true}
	docker := dockerDriver{&fakeDriver{name: "daemon", noOptions: true}}
	for _, d := range []cluster.Driver{plain, docker} {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	if got := cluster.SessionKindOf(plain); got != engine.SessionKubernetes {
		t.Errorf("SessionKindOf(a plain driver) = %q", got)
	}
	if got := cluster.SessionKindOf(docker); got != engine.SessionDocker {
		t.Errorf("SessionKindOf(a docker driver) = %q", got)
	}
	br := backends.NewRegistry()
	for _, e := range []backends.Entry{
		{Name: "k8s"},
		{Name: "compose", Sessions: []backends.SessionKind{backends.SessionDocker}},
	} {
		if err := br.AddEngine(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.AddTo(br); err != nil {
		t.Fatal(err)
	}
	resolve := func(eng, prov string) error {
		f, err := backends.Decode("backends.yaml", []byte(
			"backends:\n  x: { engine: "+eng+", cluster: { provider: "+prov+" } }\ndefault: x\n",
		))
		if err != nil {
			return err
		}
		_, err = backends.Resolve(backends.Input{Project: f}, br)
		return err
	}
	if err := resolve("compose", "daemon"); err != nil {
		t.Errorf("a docker engine on a docker provider: %v", err)
	}
	if err := resolve("k8s", "kube"); err != nil {
		t.Errorf("a kubernetes engine on a kubernetes provider: %v", err)
	}
	var ske *backends.SessionKindError
	if err := resolve("k8s", "daemon"); !errors.As(err, &ske) || ske.Session != backends.SessionDocker {
		t.Errorf("a kubernetes engine on a docker provider = %v, want a *backends.SessionKindError", err)
	}
	if err := resolve("compose", "kube"); !errors.As(err, &ske) {
		t.Errorf("a docker engine on a kubernetes provider = %v, want a *backends.SessionKindError", err)
	}
}
