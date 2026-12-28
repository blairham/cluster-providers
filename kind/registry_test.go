// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kind

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kubetest"
)

// fakeContainers stands in for the container runtime.
type fakeContainers struct {
	byName  map[string]*container
	files   map[string]string
	removed []string
	runs    int
	starts  int
	mu      sync.Mutex
}

func newFakeContainers() *fakeContainers {
	return &fakeContainers{byName: map[string]*container{}, files: map[string]string{}}
}

func (f *fakeContainers) Inspect(name string) (*container, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.byName[name]
	if !ok {
		return nil, errNoContainer
	}
	cp := *c
	cp.Labels = maps.Clone(c.Labels)
	cp.Networks = slices.Clone(c.Networks)
	return &cp, nil
}

func (f *fakeContainers) RunRegistry(name, network string, labels map[string]string, hostPort int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs++
	f.byName[name] = &container{Labels: maps.Clone(labels), Networks: []string{network}, HostPort: hostPort, Running: true}
	return nil
}

func (f *fakeContainers) Start(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.byName[name].Running = true
	return nil
}

func (f *fakeContainers) Connect(network, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byName[name].Networks = append(f.byName[name].Networks, network)
	return nil
}

func (f *fakeContainers) Remove(name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.byName, name)
	f.removed = append(f.removed, name)
	return nil
}

func (f *fakeContainers) WriteFile(node, path string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[node+":"+path] = string(data)
	return nil
}

// configMaps is a fake API server that also keeps ConfigMaps in
// kube-public, created, read and replaced as the provider does.
type configMaps struct {
	routes kubetest.Routes
	stored map[string][]byte
	mu     sync.Mutex
}

const cmPrefix = "/api/v1/namespaces/kube-public/configmaps"

func (s *configMaps) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if rest, ok := strings.CutPrefix(r.URL.Path, cmPrefix); ok {
		switch {
		case r.Method == http.MethodGet && rest != "":
			body, found := s.stored[strings.TrimPrefix(rest, "/")]
			if !found {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(body)
			return
		case r.Method == http.MethodPost || r.Method == http.MethodPut:
			// The client may send protobuf; the fake answers in JSON.
			raw, _ := io.ReadAll(r.Body)
			obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(raw, nil, nil)
			cm, ok := obj.(*corev1.ConfigMap)
			if err != nil || !ok {
				http.Error(w, "not a ConfigMap", http.StatusBadRequest)
				return
			}
			cm.APIVersion, cm.Kind = "v1", "ConfigMap"
			body, _ := json.Marshal(cm)
			s.stored[cm.Name] = body
			_, _ = w.Write(body)
			return
		}
	}
	body, ok := s.routes[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write([]byte(body))
}

func setupRegistry(t *testing.T, existing ...string) (*provider, *fakeBackend, *fakeContainers, *configMaps) {
	t.Helper()
	stray := t.TempDir()
	t.Setenv("HOME", stray)
	t.Setenv("KUBECONFIG", filepath.Join(stray, "config"))
	cms := &configMaps{routes: kubetest.DefaultRoutes("uid-kind"), stored: map[string][]byte{}}
	srv := httptest.NewTLSServer(cms)
	t.Cleanup(srv.Close)
	b := &fakeBackend{t: t, srv: &kubetest.Server{Server: srv}, clusters: existing}
	rt := newFakeContainers()
	p := newProvider(Options{Registry: true}, cluster.Settings{Owner: "me", StateDir: t.TempDir()}, b, rt)
	return p, b, rt, cms
}

func TestEnsureWithRegistry(t *testing.T) {
	p, b, rt, cms := setupRegistry(t)
	var created createConfig
	b.onCreate = func(_ string, c createConfig, _ string) error { created = c; return nil }
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if !created.Registry {
		t.Error("the cluster was created without the containerd registry patch")
	}
	c := rt.byName["dev-registry"]
	if c == nil || !c.Running || c.HostPort == 0 || !slices.Contains(c.Networks, "kind") {
		t.Fatalf("registry container = %+v", c)
	}
	if c.Labels[LabelCluster] != "dev" || c.Labels[LabelOwner] != "me" {
		t.Errorf("registry labels = %v", c.Labels)
	}
	host := "localhost:" + strconv.Itoa(c.HostPort)
	for _, node := range []string{"dev-control-plane", "dev-worker"} {
		got := rt.files[node+":/etc/containerd/certs.d/"+host+"/hosts.toml"]
		if got != "[host.\"http://dev-registry:5000\"]\n" {
			t.Errorf("%s hosts.toml = %q", node, got)
		}
	}
	cm := string(cms.stored["local-registry-hosting"])
	if !strings.Contains(cm, `"namespace":"kube-public"`) || !strings.Contains(cm, "localRegistryHosting.v1") ||
		!strings.Contains(cm, "host: localhost:"+strconv.Itoa(c.HostPort)) {
		t.Errorf("ConfigMap = %s", cm)
	}
	want := &cluster.ImageRegistry{Push: host, Pull: host}
	if info.Capabilities.Registry == nil || *info.Capabilities.Registry != *want {
		t.Errorf("Capabilities.Registry = %+v, want %+v", info.Capabilities.Registry, want)
	}
	if verr := info.Capabilities.Validate(); verr != nil {
		t.Error(verr)
	}

	// Again: the same registry and port, nothing new.
	rt.byName["dev-registry"].Running = false
	info, err = p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil || info.Created {
		t.Fatalf("second Ensure = %+v, %v", info, err)
	}
	if rt.runs != 1 || rt.starts != 1 || rt.byName["dev-registry"].HostPort != c.HostPort {
		t.Errorf(
			"second Ensure: %d runs, %d starts, port %d (was %d)",
			rt.runs,
			rt.starts,
			rt.byName["dev-registry"].HostPort,
			c.HostPort,
		)
	}

	if err := p.Delete(t.Context(), cluster.Ref{Name: "dev"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rt.removed, []string{"dev-registry"}) {
		t.Errorf("removed %v, want the registry", rt.removed)
	}
}

// Without the option, a cluster offers no registry and the runtime is only
// asked about one at Delete.
func TestNoRegistryByDefault(t *testing.T) {
	p, b, rt, _ := setupRegistry(t)
	p.opts.Registry = false
	var created createConfig
	b.onCreate = func(_ string, c createConfig, _ string) error { created = c; return nil }
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if created.Registry || info.Capabilities.Registry != nil || rt.runs != 0 {
		t.Errorf("registry off: created %+v, capabilities %+v, %d runs", created, info.Capabilities.Registry, rt.runs)
	}
}

// An existing cluster without a registry is refused before anything
// changes, and so is one whose registry container someone else made.
func TestRegistryOnAnExistingClusterIsRefused(t *testing.T) {
	p, _, rt, _ := setupRegistry(t, "theirs")
	var re *RegistryError
	_, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "theirs"}, Adopt: true})
	if !errors.As(err, &re) || !errors.Is(err, ErrRegistry) {
		t.Fatalf("got %v, want a *RegistryError", err)
	}
	if owner, _ := p.owner("theirs"); owner != "" {
		t.Error("a refused Ensure adopted the cluster")
	}
	if rt.runs != 0 || len(rt.files) != 0 {
		t.Error("a refused Ensure set up a registry")
	}

	rt.byName["theirs-registry"] = &container{
		Labels: map[string]string{LabelCluster: "theirs", LabelOwner: "someone"}, HostPort: 5001, Running: true,
	}
	if _, err := p.Ensure(
		t.Context(),
		cluster.Request{Ref: cluster.Ref{Name: "theirs"}, Adopt: true},
	); !errors.Is(
		err,
		ErrRegistry,
	) {
		t.Errorf("someone else's registry: %v, want ErrRegistry", err)
	}
}

// A container with the registry's name that this caller did not make for
// the cluster is never removed, nor used.
func TestRegistryNotOwnedIsLeftAlone(t *testing.T) {
	p, _, rt, _ := setupRegistry(t)
	rt.byName["dev-registry"] = &container{Labels: map[string]string{"other": "x"}, HostPort: 5001, Running: true}
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); !errors.Is(err, ErrRegistry) {
		t.Fatalf("Ensure = %v, want ErrRegistry", err)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "dev"}); err != nil {
		t.Fatal(err)
	}
	if len(rt.removed) != 0 || rt.byName["dev-registry"] == nil {
		t.Errorf("removed %v: a container it did not make", rt.removed)
	}
}

// A registry left behind by a cluster that is already gone goes with its
// record.
func TestDeleteRemovesALeftoverRegistry(t *testing.T) {
	p, b, rt, _ := setupRegistry(t)
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete("dev", ""); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "dev"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(rt.removed, []string{"dev-registry"}) {
		t.Errorf("removed %v", rt.removed)
	}
}

func TestContainerdRegistryPatch(t *testing.T) {
	want := "[plugins.\"io.containerd.grpc.v1.cri\".registry]\n  config_path = \"/etc/containerd/certs.d\"\n"
	if got := containerdRegistryPatch(); got != want {
		t.Errorf("patch = %q", got)
	}
}
