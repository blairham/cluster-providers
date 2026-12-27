// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dial_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/blairham/plugin-registry/launch"
	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	"go.yaml.in/yaml/v3"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/conformance"
	"github.com/blairham/cluster-providers/internal/kubetest"
	"github.com/blairham/cluster-providers/internal/session"
	"github.com/blairham/cluster-providers/plugin"
	"github.com/blairham/cluster-providers/plugin/dial"
)

func TestMain(m *testing.M) {
	if servePlugin() {
		return
	}
	os.Exit(m.Run())
}

// fixture is a fake API server and its kubeconfig file, with HOME and
// KUBECONFIG pointed away from the real ones.
type fixture struct {
	srv  *kubetest.Server
	path string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KUBECONFIG", filepath.Join(dir, "absent"))
	srv := kubetest.Start(t, kubetest.DefaultRoutes("uid-1"))
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, srv.Kubeconfig("web"), 0o600); err != nil {
		t.Fatal(err)
	}
	return fixture{srv: srv, path: path}
}

// manager launches plugins for one test and stops them when it ends.
func manager(t *testing.T) *launch.Manager {
	t.Helper()
	m := launch.New(launch.Options{Host: "dial-test", Stderr: io.Discard})
	t.Cleanup(m.Close)
	return m
}

func (f fixture) spec(driver string) launch.Spec {
	return launch.Spec{
		Path: os.Args[0], Name: "cluster/test/" + driver,
		Env: []string{driverEnv + "=" + driver, kubeconfigEnv + "=" + f.path},
	}
}

func provider(t *testing.T, f fixture, driver string) cluster.Driver {
	t.Helper()
	d, err := dial.Provider(t.Context(), manager(t), f.spec(driver))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

var owner = cluster.Settings{Owner: "test"}

// rawOptions is v as a dialed driver's options.
func rawOptions(t *testing.T, v any) *plugin.RawOptions {
	t.Helper()
	o, ok := v.(*plugin.RawOptions)
	if !ok {
		t.Fatalf("options are %T, want *plugin.RawOptions", v)
	}
	return o
}

// TestCreatingProviderConformsOverTheWire runs the conformance suite on a
// provider that creates clusters, served by a plugin.
func TestCreatingProviderConformsOverTheWire(t *testing.T) {
	f := newFixture(t)
	conformance.Provider(t, conformance.Harness{
		Driver:   provider(t, f, "memory"),
		Unowned:  cluster.Ref{Name: "theirs"},
		Grant:    cluster.Grant{Namespace: "web", ServiceAccount: "api", Role: "reader"},
		Settings: owner,
	})
}

// TestExistingConformsOverTheWire runs it on the existing provider, served
// by a plugin, with its options sent as YAML.
func TestExistingConformsOverTheWire(t *testing.T) {
	f := newFixture(t)
	d := provider(t, f, "existing")
	opts, ok := d.Options().(*plugin.RawOptions)
	if !ok {
		t.Fatalf("options are %T", d.Options())
	}
	if err := opts.Set([]byte("kubeconfig: " + f.path + "\n")); err != nil {
		t.Fatal(err)
	}
	conformance.Provider(t, conformance.Harness{
		Driver: d, Options: opts, Ref: cluster.Ref{Name: "web"}, Unowned: cluster.Ref{Name: "web"}, Settings: owner,
	})
}

func TestTypedErrorsCrossTheWire(t *testing.T) {
	f := newFixture(t)
	d := provider(t, f, "memory")
	ctx := t.Context()
	p, err := d.Open(ctx, nil, owner)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Lookup(ctx, cluster.Ref{Name: "missing"})
	var nf *cluster.NotFoundError
	if !errors.Is(err, cluster.ErrNotFound) || !errors.As(err, &nf) || nf.Ref.Name != "missing" ||
		nf.Provider != "memory" {
		t.Errorf("Lookup of a missing cluster: %v (%+v)", err, nf)
	}
	err = p.Delete(ctx, cluster.Ref{Name: "theirs"})
	var no *cluster.NotOwnedError
	if !errors.As(err, &no) || no.Owner != "someone-else" {
		t.Errorf("Delete of another owner's cluster: %v", err)
	}
	if _, err := d.Open(ctx, nil, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("Open without an owner: %v", err)
	}
	huge := rawOptions(t, d.Options())
	if err := huge.Set([]byte("size: huge")); err != nil {
		t.Fatal(err)
	}
	var oe *cluster.OptionsError
	if _, err := d.Open(ctx, huge, owner); !errors.As(err, &oe) || !slices.Contains(oe.Problems, "size huge is too big") {
		t.Errorf("Open with options the plugin refuses: %v", err)
	}
	// Options the caller did not check are checked again by the plugin.
	unchecked := plugin.NewRawOptions(nil)
	if err := unchecked.Set([]byte("color: blue")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Open(ctx, unchecked, owner); !errors.As(err, &oe) || !strings.Contains(err.Error(), "color") {
		t.Errorf("Open with an unknown option: %v", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.Lookup(ctx, cluster.Ref{Name: "missing"}); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled call: %v, want context.Canceled", err)
	}
}

func TestProgressCrossesTheWire(t *testing.T) {
	f := newFixture(t)
	p, err := provider(t, f, "memory").Open(t.Context(), nil, owner)
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu     sync.Mutex
		events []cluster.Event
	)
	ctx := cluster.WithProgress(t.Context(), func(e cluster.Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	})
	info, err := p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != "test" || info.Capabilities.WorkloadIdentity == nil {
		t.Errorf("Ensure returned %+v", info)
	}
	want := []cluster.Event{
		{Source: "memory", Op: cluster.OpEnsure, Step: "create", Message: "making dev"},
		{Source: "memory", Op: cluster.OpEnsure, Step: "create", Message: "made dev", Done: true},
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(events, want) {
		t.Errorf("events %+v, want %+v", events, want)
	}
}

func TestOptionsAreCheckedAgainstThePluginsSchema(t *testing.T) {
	f := newFixture(t)
	d := provider(t, f, "memory")
	reg := cluster.NewRegistry()
	if err := reg.Register(d); err != nil {
		t.Fatal(err)
	}
	b := backends.NewRegistry()
	if err := b.AddEngine(backends.Entry{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddTo(b); err != nil {
		t.Fatal(err)
	}
	resolve := func(file string) (*backends.Resolved, error) {
		fl, err := backends.Decode("backends.yaml", []byte(file))
		if err != nil {
			return nil, err
		}
		return backends.Resolve(backends.Input{Project: fl}, b)
	}
	r, err := resolve(`
defaults:
  cluster: {provider: memory, options: {size: small, zones: [a]}}
default: dev
backends:
  dev:
    engine: web
    cluster: {provider: memory, options: {zones: [b, c]}}
`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := rawOptions(t, r.ProviderOptions.Value).YAML()
	if err != nil {
		t.Fatal(err)
	}
	var merged memOptions
	if err := yaml.Unmarshal(got, &merged); err != nil {
		t.Fatal(err)
	}
	if merged.Size != "small" || !slices.Equal(merged.Zones, []string{"b", "c"}) {
		t.Errorf("layered options %+v (%s), want the backend's zones over the defaults' size", merged, got)
	}
	if _, err := reg.Open(t.Context(), "memory", r.ProviderOptions.Value, owner); err != nil {
		t.Errorf("opening with the resolved options: %v", err)
	}
	for _, bad := range []string{
		"{size: small, color: blue}", // unknown key
		"{zones: a}",                 // wrong type
	} {
		_, err := resolve(
			"default: dev\nbackends:\n  dev:\n    engine: web\n    cluster: {provider: memory, options: " + bad + "}\n",
		)
		if err == nil {
			t.Errorf("options %s were accepted", bad)
		}
	}
}

func TestSessionsCrossTheWire(t *testing.T) {
	f := newFixture(t)
	p, err := provider(t, f, "memory").Open(t.Context(), nil, owner)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err = p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	s, err := p.Open(ctx, cluster.Ref{Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if s.Cluster() != (engine.Cluster{Provider: "memory", Name: "dev", ID: "id-dev"}) {
		t.Errorf("cluster %+v", s.Cluster())
	}
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if v, verr := kube.Discovery().ServerVersion(); verr != nil || v.GitVersion != "v1.33.0" {
		t.Errorf("reaching the API server through the session: %v %v", v, verr)
	}
	na, ok := s.(cluster.NodeAccess)
	if !ok {
		t.Fatal("the session lost its node access on the wire")
	}
	n, err := na.Nodes(ctx)
	if err != nil || n.Runtime != "docker" || !slices.Equal(n.Names, []string{"cp", "worker"}) {
		t.Errorf("Nodes: %+v %v", n, err)
	}
	if _, layered := s.Host(); layered || s.Names() != nil {
		t.Error("a plain session reports a host or a name map")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Kubeconfig(ctx); err == nil {
		t.Error("a closed session still hands out a kubeconfig")
	}
	if err := s.Close(); err != nil {
		t.Errorf("closing twice: %v", err)
	}
}

// hostProvider is the in-process host a layered plugin is opened on: it
// hands out sessions to the fake API server and records grants.
type hostProvider struct {
	cluster.Provider
	f      fixture
	grants []cluster.Grant
	mu     sync.Mutex
}

func (*hostProvider) Name() string { return "host" }

func (h *hostProvider) Lookup(_ context.Context, ref cluster.Ref) (*cluster.Info, error) {
	return &cluster.Info{Ref: ref, Provider: "host", ID: "host-id"}, nil
}

func (h *hostProvider) Open(_ context.Context, ref cluster.Ref) (cluster.Session, error) {
	return session.New(engine.Cluster{Provider: "host", Name: ref.Name, ID: "host-id"},
		h.f.srv.Kubeconfig(ref.Name), cluster.Capabilities{}), nil
}

func (h *hostProvider) Grant(_ context.Context, _ cluster.Ref, g cluster.Grant) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.grants = append(h.grants, g)
	return nil
}

func TestALayeredPluginReachesItsHostInTheCaller(t *testing.T) {
	f := newFixture(t)
	d := provider(t, f, "layer")
	if _, ok := d.(cluster.LayeredDriver); !ok {
		t.Fatalf("the layered plugin's driver is %T, not a LayeredDriver", d)
	}
	reg := cluster.NewRegistry()
	if err := reg.Register(d); err != nil {
		t.Fatal(err)
	}
	host := &hostProvider{f: f}
	ctx := t.Context()
	p, err := reg.OpenOn(ctx, "layer", host, cluster.Ref{Name: "base"}, nil, owner)
	if err != nil {
		t.Fatal(err)
	}
	info, err := p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: "stack"}})
	if err != nil {
		t.Fatal(err)
	}
	if info.Host == nil || info.Host.ID != "host-id" || info.Host.Ref.Name != "base" {
		t.Errorf("the layered cluster's host %+v", info.Host)
	}
	s, err := p.Open(ctx, cluster.Ref{Name: "stack"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	hs, ok := s.Host()
	if !ok || hs.Cluster().Provider != "host" || hs.Cluster().Name != "base" {
		t.Fatalf("the session's host %v %v", hs, ok)
	}
	if kc, err := hs.Kubeconfig(ctx); err != nil || !strings.Contains(string(kc), f.srv.URL) {
		t.Errorf("the host session's kubeconfig: %v", err)
	}
	obj, ok := s.Names().HostObject(cluster.Object{Resource: "pods", Namespace: "web", Name: "api"})
	if !ok || obj.Name != "api-x-web-x-stack" || obj.Namespace != "vcluster-stack" {
		t.Errorf("HostObject: %+v %v", obj, ok)
	}
	if _, ok := s.Names().HostObject(cluster.Object{Resource: "configmaps", Name: "x"}); ok {
		t.Error("an object the name map does not sync was mapped")
	}
	if err := p.Grant(
		ctx,
		cluster.Ref{Name: "stack"},
		cluster.Grant{Namespace: "web", ServiceAccount: "api", Role: "r"},
	); err != nil {
		t.Fatal(err)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if len(host.grants) != 1 || host.grants[0].ServiceAccount != "api-twin" {
		t.Errorf("the host's grants %+v", host.grants)
	}
}

// probeSession opens an in-process session to the fake API server named
// name, layered on a host when layered is set.
func probeSession(f fixture, name string, layered bool) cluster.Session {
	cl := engine.Cluster{Provider: "local", Name: name, ID: "id-" + name}
	if !layered {
		return session.New(cl, f.srv.Kubeconfig(name), cluster.Capabilities{})
	}
	host := session.New(
		engine.Cluster{Provider: "local", Name: "base", ID: "base"},
		f.srv.Kubeconfig("base"),
		cluster.Capabilities{},
	)
	return session.New(cl, f.srv.Kubeconfig(name), cluster.Capabilities{Layered: true},
		session.WithHost(host, layerNames{vc: name}))
}

func probeAddon(t *testing.T, f fixture) addon.Driver {
	t.Helper()
	d, err := dial.Addon(t.Context(), manager(t), f.spec("probe"))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAddonConformsOverTheWire(t *testing.T) {
	f := newFixture(t)
	for _, layered := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "layered"}[layered], func(t *testing.T) {
			conformance.Addon(t, conformance.AddonHarness{
				Driver:   probeAddon(t, f),
				Session:  func(*testing.T) cluster.Session { return probeSession(f, "dev", layered) },
				Settings: owner,
			})
		})
	}
}

func TestAddonCallsCarryProgressErrorsAndOutputs(t *testing.T) {
	f := newFixture(t)
	d := probeAddon(t, f)
	opts := rawOptions(t, d.Options())
	if err := opts.Set([]byte("prefix: cache.")); err != nil {
		t.Fatal(err)
	}
	a, err := d.Open(t.Context(), opts, owner)
	if err != nil {
		t.Fatal(err)
	}
	var events []cluster.Event
	ctx := cluster.WithProgress(t.Context(), func(e cluster.Event) { events = append(events, e) })
	st, err := a.Install(ctx, probeSession(f, "dev", false))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Endpoints) != 1 || st.Endpoints[0].Port != 8080 || st.Version != "v1" {
		t.Errorf("status %+v", st)
	}
	if len(events) != 1 || events[0].Message != "probing dev" || events[0].Op != cluster.OpInstall {
		t.Errorf("events %+v", events)
	}
	if _, err = a.Install(ctx, probeSession(f, "no-probes", false)); !errors.Is(err, cluster.ErrUnsupported) {
		t.Errorf("Install on a cluster it cannot run on: %v", err)
	}
	o, ok := a.(addon.Outputter)
	if !ok {
		t.Fatal("the add-on lost its outputs on the wire")
	}
	out, err := o.Outputs(t.Context())
	if err != nil || out.Prefix != "cache." || out.Values["cache.host"] != "probe.probe.svc" ||
		out.Services["cache/web"].Outputs["host"] != "probe" {
		t.Errorf("outputs %+v %v", out, err)
	}
}

// TestRealKindConformsOverTheWire runs the suite on the kind provider
// served by a plugin, against real docker. CI only.
func TestRealKindConformsOverTheWire(t *testing.T) {
	if os.Getenv("CLUSTER_PROVIDERS_REAL_KIND") == "" {
		t.Skip("set CLUSTER_PROVIDERS_REAL_KIND=1 to run against real docker")
	}
	d, err := dial.Provider(t.Context(), manager(t), launch.Spec{
		Path: os.Args[0], Name: "cluster/provider/kind", Env: []string{driverEnv + "=kind"},
	})
	if err != nil {
		t.Fatal(err)
	}
	conformance.Provider(t, conformance.Harness{
		Driver:   d,
		Ref:      cluster.Ref{Name: "wire-conformance"},
		Settings: cluster.Settings{Owner: "wire-conformance", StateDir: t.TempDir()},
	})
}
