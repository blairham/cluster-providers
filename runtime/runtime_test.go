// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package runtime_test

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/docker"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/internal/kubetest"
	"github.com/blairham/cluster-providers/runtime"
)

func TestMain(m *testing.M) {
	if servePlugin() {
		return
	}
	os.Exit(m.Run())
}

// links is a plugin source: each address resolves to a link to this test
// binary named for the fake plugin it serves.
type links struct {
	dir   string
	asked []string
	mu    sync.Mutex
}

func newLinks(t *testing.T, names ...string) *links {
	t.Helper()
	l := &links{dir: t.TempDir()}
	for _, n := range names {
		if err := os.Symlink(os.Args[0], filepath.Join(l.dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

func (l *links) Plugin(_ context.Context, address string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked = append(l.asked, address)
	_, name, _ := strings.Cut(
		strings.TrimPrefix(
			strings.TrimPrefix(strings.TrimPrefix(address, runtime.ProviderType), runtime.AddonType),
			runtime.EngineType,
		),
		"/",
	)
	path := filepath.Join(l.dir, name)
	if _, err := os.Lstat(path); err != nil {
		return "", fmt.Errorf("no plugin at %s", address)
	}
	return path, nil
}

type events struct {
	got []cluster.Event
	mu  sync.Mutex
}

func (e *events) add(ev cluster.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got = append(e.got, ev)
}

func (e *events) messages() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, 0, len(e.got))
	for _, ev := range e.got {
		out = append(out, ev.Message)
	}
	return out
}

type fixture struct {
	rt    *runtime.Runtime
	mem   memDriver
	links *links
	ev    *events
	notes *[]string
}

func newFixture(t *testing.T, plugins ...string) fixture {
	t.Helper()
	return newFixtureOf(t, nil, nil, plugins...)
}

// newFixtureWith is newFixture with compiled-in engines, and the docker
// provider beside the in-memory one, for an engine that needs no cluster.
func newFixtureWith(t *testing.T, engines []engine.Driver, plugins ...string) fixture {
	t.Helper()
	reg := engine.NewRegistry()
	for _, d := range engines {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	return newFixtureOf(t, reg, []cluster.Driver{docker.Driver()}, plugins...)
}

func newFixtureOf(t *testing.T, engines *engine.Registry, more []cluster.Driver, plugins ...string) fixture {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KUBECONFIG", filepath.Join(dir, "absent"))
	f := fixture{mem: newMem(), links: newLinks(t, plugins...), ev: &events{}, notes: &[]string{}}
	providers := cluster.NewRegistry()
	addons := addon.NewRegistry()
	if err := errors.Join(providers.Register(f.mem), addons.Register(noteDriver{log: f.notes})); err != nil {
		t.Fatal(err)
	}
	for _, d := range more {
		if err := providers.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	rt, err := runtime.New(runtime.Options{
		Tool: "runtime-test", Owner: "test", Providers: providers, Addons: addons,
		Plugins: f.links, Progress: f.ev.add, Engines: engines,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() }) //nolint:errcheck // the test is over
	f.rt = rt
	return f
}

// resolve resolves backends.yaml content against the runtime's providers,
// with the plugins named, then applies the overrides.
func (f fixture) resolve(t *testing.T, src string, env, sets []string, plugins ...string) *backends.Resolved {
	t.Helper()
	reg := backends.NewRegistry()
	if err := reg.AddEngine(backends.Entry{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	if err := f.rt.AddTo(t.Context(), reg, plugins...); err != nil {
		t.Fatalf("AddTo: %v", err)
	}
	file, err := backends.Decode("backends.yaml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	r, err := backends.Resolve(backends.Input{Project: file}, reg)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if err := backends.Override(r, reg, env, sets); err != nil {
		t.Fatalf("Override: %v", err)
	}
	return r
}

// UninstallInstalled removes the add-ons this Up installed, last first, and
// leaves one that was on the cluster before the Up.
func TestUninstallInstalledLeavesWhatWasThere(t *testing.T) {
	f := newFixture(t)
	r := f.resolve(t, "defaults: { engine: web, cluster: { provider: mem } }\n", nil, nil)
	// An earlier Up installed "owner" and kept the cluster.
	env, err := f.rt.Up(t.Context(), runtime.Backend{
		Resolved: r, Name: "dev",
		Addons: []runtime.AddonChoice{{Name: "note", Options: []byte("text: owner")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(env.Installed, []string{"note"}) {
		t.Fatalf("first Up installed %q", env.Installed)
	}
	if err = env.Close(); err != nil {
		t.Fatal(err)
	}
	*f.notes = (*f.notes)[:0:0]
	*f.notes = append(*f.notes, "install owner on dev")

	env, err = f.rt.Up(t.Context(), runtime.Backend{
		Resolved: r, Name: "dev",
		Addons: []runtime.AddonChoice{
			{Name: "note", Options: []byte("text: owner")},
			{Name: "note", Options: []byte("text: a")},
			{Name: "note", Options: []byte("text: b")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(env.Installed, []string{"note", "note"}) {
		t.Fatalf("Installed %q, want the two notes this Up installed", env.Installed)
	}
	if err = env.Down(t.Context(), runtime.Down{UninstallInstalled: true}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"install owner on dev", "install owner on dev", "install a on dev", "install b on dev",
		"uninstall b on dev", "uninstall a on dev",
	}
	if !slices.Equal(*f.notes, want) {
		t.Errorf("add-on calls %q, want %q", *f.notes, want)
	}
	if !f.mem.st.has("dev") {
		t.Error("Down without Delete deleted the cluster")
	}
}

func TestUpAndDownOnACompiledInProvider(t *testing.T) {
	f := newFixture(t)
	r := f.resolve(t, "defaults: { engine: web, cluster: { provider: mem, options: { size: small } } }\n",
		nil, []string{"cluster.size=big"})
	env, err := f.rt.Up(t.Context(), runtime.Backend{
		Resolved: r, Name: "dev",
		Addons: []runtime.AddonChoice{{Name: "note", Options: []byte("text: hello")}},
	})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if env.Info.ID != "mem-dev-big" || !env.Info.Created || env.HostInfo != nil {
		t.Errorf("info %+v, host %+v", env.Info, env.HostInfo)
	}
	if env.Session.Cluster().Name != "dev" {
		t.Errorf("session cluster %+v", env.Session.Cluster())
	}
	if !slices.Contains(f.ev.messages(), "ensuring dev") {
		t.Errorf("progress %q", f.ev.messages())
	}
	if err = env.Down(t.Context(), runtime.Down{Uninstall: true, Delete: true}); err != nil {
		t.Fatalf("Down: %v", err)
	}
	if want := []string{"install hello on dev", "uninstall hello on dev"}; !slices.Equal(*f.notes, want) {
		t.Errorf("add-on calls %q, want %q", *f.notes, want)
	}
	if f.mem.st.has("dev") {
		t.Error("Down with Delete left the cluster")
	}
	// Up again finds it gone and creates it; Close removes nothing.
	env, err = f.rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Close(); err != nil {
		t.Fatal(err)
	}
	if !f.mem.st.has("dev") {
		t.Error("Close deleted the cluster")
	}
}

func TestUpRefusesAClusterItDoesNotOwnUnlessAdopting(t *testing.T) {
	f := newFixture(t)
	f.mem.st.clusters["dev"] = "someone-else"
	r := f.resolve(t, "defaults: { engine: web, cluster: { provider: mem } }\n", nil, nil)
	_, err := f.rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "dev"})
	var no *cluster.NotOwnedError
	if !errors.As(err, &no) || no.Owner != "someone-else" {
		t.Fatalf("Up on another owner's cluster: %v", err)
	}
	env, err := f.rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "dev", Adopt: true})
	if err != nil {
		t.Fatal(err)
	}
	_ = env.Close() //nolint:errcheck // nothing to check
	if f.mem.st.clusters["dev"] != "test" {
		t.Errorf("adopting left the owner %q", f.mem.st.clusters["dev"])
	}
}

func TestAttachNeverCreatesInstallsOrDeletes(t *testing.T) {
	f := newFixture(t)
	r := f.resolve(
		t,
		"defaults:\n  engine: web\n  cluster: { provider: mem }\n  addons: [{ name: note, options: { text: hi } }]\n",
		nil,
		nil,
	)

	// Nothing there: not found, and nothing made.
	_, err := f.rt.Attach(t.Context(), runtime.Backend{Resolved: r, Name: "dev"})
	if !errors.Is(err, cluster.ErrNotFound) {
		t.Fatalf("Attach to a missing cluster: %v, want ErrNotFound", err)
	}
	if f.mem.st.has("dev") {
		t.Fatal("Attach created the cluster")
	}

	// A cluster someone else made is attached as it is.
	f.mem.st.clusters["dev"] = "someone-else"
	env, err := f.rt.Attach(t.Context(), runtime.Backend{Resolved: r, Name: "dev"})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	if !env.Attached() || env.Info.Created || env.Session.Cluster().Name != "dev" {
		t.Errorf("attached %t, info %+v, session %+v", env.Attached(), env.Info, env.Session.Cluster())
	}
	if len(*f.notes) != 0 || env.Addons != nil {
		t.Errorf("Attach installed add-ons: %q %+v", *f.notes, env.Addons)
	}
	if err = env.Down(t.Context(), runtime.Down{Uninstall: true, Delete: true}); err == nil {
		t.Error("Down with Delete on an attached environment succeeded")
	}
	if f.mem.st.clusters["dev"] != "someone-else" || len(*f.notes) != 0 {
		t.Errorf("Down touched an attached cluster: owner %q, add-on calls %q", f.mem.st.clusters["dev"], *f.notes)
	}
}

func TestALayeredVClusterAndAddonFromPlugins(t *testing.T) {
	f := newFixture(t, "vcluster", "probe")
	src := `defaults:
  engine: web
  cluster: { provider: mem, options: { size: big } }
  vcluster: { exposure: port-forward }
`
	r := f.resolve(t, src, []string{"vcluster.exposure=load-balancer"}, nil, "vcluster")
	if r.OptionLayers["vcluster.exposure"] != backends.LayerEnv {
		t.Errorf("vcluster option layers %v", r.OptionLayers)
	}
	env, err := f.rt.Up(t.Context(), runtime.Backend{
		Resolved: r, Name: "alice", Host: "shared",
		Addons: []runtime.AddonChoice{{Name: "probe", Options: []byte("prefix: p.")}},
	})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if env.HostInfo == nil || env.HostInfo.ID != "mem-shared-big" {
		t.Errorf("host %+v", env.HostInfo)
	}
	// The plugin reached the host in this process to name its cluster.
	if env.Info.ID != "vc-alice-load-balancer-on-mem-shared-big" || env.Info.Provider != "vcluster" {
		t.Errorf("info %+v", env.Info)
	}
	if !env.Session.Capabilities().Layered || env.Session.Cluster().Name != "alice" {
		t.Errorf("session %+v %+v", env.Session.Cluster(), env.Session.Capabilities())
	}
	out := env.Outputs["probe"]
	if out == nil || out.Values["p.url"] != "http://probe" {
		t.Errorf("outputs %+v", env.Outputs)
	}
	// What Install returned crossed the wire and is kept, endpoints included.
	want := addon.Endpoint{Name: "web", Namespace: "probe", Service: "probe", Port: 8080}
	if st := env.Addons["probe"]; st == nil || !st.Installed || len(st.Endpoints) != 1 || st.Endpoints[0] != want {
		t.Errorf("add-on statuses %+v", env.Addons)
	}
	if !slices.Contains(f.ev.messages(), "probing alice") {
		t.Errorf("the plugin's progress did not arrive: %q", f.ev.messages())
	}
	if want := []string{"cluster/provider/vcluster", "cluster/addon/probe"}; !slices.Equal(f.links.asked, want) {
		t.Errorf("plugins asked for %q, want %q", f.links.asked, want)
	}
	// Deleting the environment leaves a shared host alone.
	if err = env.Down(t.Context(), runtime.Down{Uninstall: true, Delete: true}); err != nil {
		t.Fatalf("Down: %v", err)
	}
	if !f.mem.st.has("shared") {
		t.Error("Down without DeleteHost deleted the host")
	}

	// A second environment on the same host reuses the launched plugins.
	env, err = f.rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "bob", Host: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Down(t.Context(), runtime.Down{Delete: true, DeleteHost: true}); err != nil {
		t.Fatal(err)
	}
	if f.mem.st.has("shared") || len(f.links.asked) != 2 {
		t.Errorf("host left %v, plugins asked %q", f.mem.st.has("shared"), f.links.asked)
	}
}

func TestPluginOptionsAreCheckedAgainstTheirSchema(t *testing.T) {
	f := newFixture(t, "vcluster", "probe")
	reg := backends.NewRegistry()
	if err := errors.Join(
		reg.AddEngine(backends.Entry{Name: "web"}),
		f.rt.AddTo(t.Context(), reg, "vcluster"),
	); err != nil {
		t.Fatal(err)
	}
	file, err := backends.Decode("backends.yaml", []byte(
		"defaults: { engine: web, cluster: { provider: mem }, vcluster: { exposures: slot } }\n",
	))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = backends.Resolve(backends.Input{Project: file}, reg); err == nil ||
		!strings.Contains(err.Error(), `unknown field "exposures"`) {
		t.Errorf("a misspelled plugin option: %v", err)
	}
	r := f.resolve(t, "defaults: { engine: web, cluster: { provider: mem } }\n", nil, nil)
	_, err = f.rt.Up(t.Context(), runtime.Backend{
		Resolved: r, Name: "dev",
		Addons: []runtime.AddonChoice{{Name: "probe", Options: []byte("prefixx: p.")}},
	})
	if err == nil || !strings.Contains(err.Error(), "prefixx") {
		t.Errorf("a misspelled plugin add-on option: %v", err)
	}
}

func TestUpReportsWhatIsMissing(t *testing.T) {
	f := newFixture(t, "misnamed")
	r := f.resolve(t, "defaults: { engine: web, cluster: { provider: mem } }\n", nil, nil)
	cases := []struct {
		name string
		want string
		b    runtime.Backend
	}{
		{name: "no resolved backend", b: runtime.Backend{Name: "dev"}, want: "no resolved backend"},
		{name: "no name", b: runtime.Backend{Resolved: r}, want: "no environment name"},
		{
			name: "an add-on nowhere",
			b:    runtime.Backend{Resolved: r, Name: "dev", Addons: []runtime.AddonChoice{{Name: "absent"}}},
			want: "no plugin at cluster/addon/absent",
		},
		{
			name: "a plugin that is something else",
			b:    runtime.Backend{Resolved: r, Name: "dev", Addons: []runtime.AddonChoice{{Name: "misnamed"}}},
			want: `the plugin at cluster/addon/misnamed is "other"`,
		},
		{
			name: "a compiled-in add-on's unknown option",
			b: runtime.Backend{
				Resolved: r, Name: "dev", Addons: []runtime.AddonChoice{{Name: "note", Options: []byte("txet: x")}},
			},
			want: "txet",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := f.rt.Up(t.Context(), c.b); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Up: %v, want %q", err, c.want)
			}
		})
	}
}

func TestWithoutAPluginSourceOnlyCompiledInProvidersOpen(t *testing.T) {
	rt, err := runtime.New(runtime.Options{Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() }) //nolint:errcheck // the test is over
	for _, name := range []string{"kind", "existing"} {
		if _, err := rt.Provider(t.Context(), name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"prometheus", "standins"} {
		if _, err := rt.Addon(t.Context(), name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	var unknown *cluster.UnknownProviderError
	if _, err := rt.Provider(t.Context(), "vcluster"); !errors.As(err, &unknown) {
		t.Errorf("vcluster without plugins: %v", err)
	}
	if _, err := runtime.New(runtime.Options{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("New without an owner: %v", err)
	}
}

// execHost is a fake API server that answers only a request carrying the
// exec credential plugin's token, and the kubeconfig that reaches it
// through that plugin.
type execHost struct {
	kubeconfig string // path
	log        string // the credential plugin's log
	tokens     []string
	mu         sync.Mutex
}

func newExecHost(t *testing.T, credentialPath string) *execHost {
	t.Helper()
	dir := t.TempDir()
	h := &execHost{kubeconfig: filepath.Join(dir, "config"), log: filepath.Join(dir, "credential.log")}
	routes := kubetest.DefaultRoutes("uid-host")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.tokens = append(h.tokens, r.Header.Get("Authorization"))
		h.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+credentialToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body)) //nolint:errcheck // a fake server
	}))
	t.Cleanup(srv.Close)
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	cfg := `apiVersion: v1
kind: Config
current-context: host
clusters:
- name: host
  cluster: {server: "` + srv.URL + `", certificate-authority-data: ` + base64.StdEncoding.EncodeToString(ca) + `}
users:
- name: host
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1
      command: ` + credentialPath + `
      interactiveMode: Never
      env: [{name: RUNTIME_TEST_CREDENTIAL_LOG, value: "` + h.log + `"}]
contexts:
- {name: host, context: {cluster: host, user: host}}
`
	if err := os.WriteFile(h.kubeconfig, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return h
}

// ranIn returns the processes the credential plugin ran for.
func (h *execHost) ranIn(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile(h.log)
	if err != nil {
		t.Fatalf("the credential plugin never ran: %v", err)
	}
	return strings.Fields(string(b))
}

// TestALayeredVClusterOnAnExecCredentialHost layers the vcluster plugin, with
// a slot exposure, on the existing provider whose kubeconfig's user runs an
// exec credential plugin. The plugin claims its slot on the host's API server
// through the host session served back from this process, so the credential
// plugin must run in the plugin's process and its token reach the server.
func TestALayeredVClusterOnAnExecCredentialHost(t *testing.T) {
	links := newLinks(t, "vcluster", "credential")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "absent"))
	host := newExecHost(t, filepath.Join(links.dir, "credential"))
	providers := cluster.NewRegistry()
	if err := providers.Register(existing.Driver()); err != nil {
		t.Fatal(err)
	}
	rt, err := runtime.New(runtime.Options{Tool: "runtime-test", Owner: "test", Providers: providers, Plugins: links})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() }) //nolint:errcheck // the test is over
	f := fixture{rt: rt}
	src := `defaults:
  engine: web
  cluster: { provider: existing, options: { kubeconfig: "` + host.kubeconfig + `" } }
  vcluster: { exposure: slot }
`
	r := f.resolve(t, src, nil, nil, "vcluster")
	env, err := rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "alice", Host: "host"})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	t.Cleanup(func() { _ = env.Close() }) //nolint:errcheck // the test is over
	if env.HostInfo == nil || env.HostInfo.Provider != "existing" || !strings.Contains(env.Info.ID, "-slot-on-") {
		t.Errorf("host %+v, info %+v", env.HostInfo, env.Info)
	}
	self := strconv.Itoa(os.Getpid())
	ran := host.ranIn(t)
	if !slices.ContainsFunc(ran, func(p string) bool { return p != self }) {
		t.Errorf(
			"the credential plugin ran only in this process (%s): %v; the vcluster plugin never reached the host",
			self,
			ran,
		)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if !slices.Contains(host.tokens, "Bearer "+credentialToken) {
		t.Errorf("the credential's token never reached the server: %q", host.tokens)
	}
}

func TestUpInstallsTheBackendsAddons(t *testing.T) {
	f := newFixture(t, "probe")
	src := `defaults:
  engine: web
  cluster: { provider: mem }
  addons:
    - { name: note, options: { text: from-file } }
    - { name: probe, options: { prefix: file. } }
`
	// An add-on plugin is named by its address, as a plugins: map has it.
	r := f.resolve(t, src, []string{"addons.note.text=from-env"}, []string{"addons.probe.prefix=p."},
		"ghcr.io/example/cluster/addon/probe")
	env, err := f.rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "dev"})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if out := env.Outputs["probe"]; out == nil || out.Values["p.url"] != "http://probe" {
		t.Errorf("probe outputs %+v", env.Outputs)
	}
	if err = env.Down(t.Context(), runtime.Down{Uninstall: true, Delete: true}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"install from-env on dev", "uninstall from-env on dev"}; !slices.Equal(*f.notes, want) {
		t.Errorf("add-on calls %q, want %q", *f.notes, want)
	}

	// A caller's own list replaces the backend's; an empty one installs none.
	*f.notes = nil
	env, err = f.rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "dev", Addons: []runtime.AddonChoice{}})
	if err != nil {
		t.Fatal(err)
	}
	_ = env.Close() //nolint:errcheck // nothing to check
	if len(*f.notes) != 0 || len(env.Outputs) != 0 {
		t.Errorf("an empty list installed %q %v", *f.notes, env.Outputs)
	}
}

func TestAddToRefusesAnUnknownAddonPlugin(t *testing.T) {
	f := newFixture(t)
	reg := backends.NewRegistry()
	err := f.rt.AddTo(t.Context(), reg, "cluster/addon/absent")
	if err == nil || !strings.Contains(err.Error(), `add-on "absent"`) {
		t.Errorf("AddTo with a missing add-on plugin: %v", err)
	}
	if got := reg.Names(backends.KindAddon); !slices.Equal(got, []string{"note"}) {
		t.Errorf("compiled-in add-ons registered %v", got)
	}
}
