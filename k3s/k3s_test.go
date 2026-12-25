// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package k3s

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/moby/moby/api/types/network"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kubetest"
)

// fakeBackend stands in for docker. Every cluster it knows is served by one
// fake API server, published on the server's own port.
type fakeBackend struct {
	createErr error
	srv       *kubetest.Server
	nodes     map[string]*node
	created   []createSpec
	removed   []string
	mu        sync.Mutex
}

func (f *fakeBackend) Find(_ context.Context, name string) (*node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, ok := f.nodes[name]
	if !ok {
		return nil, errNoContainer
	}
	return n, nil
}

func (f *fakeBackend) Create(_ context.Context, s createSpec) (*node, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, s)
	if f.createErr != nil {
		return nil, f.createErr
	}
	n := &node{ID: "id-" + s.Name, Running: true, APIPort: f.port()}
	f.nodes[s.Name] = n
	return n, nil
}

func (f *fakeBackend) port() int {
	u, _ := url.Parse(f.srv.URL) //nolint:errcheck // httptest's URL always parses
	p, _ := strconv.Atoi(u.Port())
	return p
}

// Kubeconfig is what k3s writes: a "default" context at the container's
// own 127.0.0.1:6443.
func (f *fakeBackend) Kubeconfig(context.Context, string) ([]byte, error) {
	cfg, err := clientcmd.Load(f.srv.Kubeconfig("default"))
	if err != nil {
		return nil, err
	}
	cfg.Clusters["default"].Server = "https://127.0.0.1:6443"
	return clientcmd.Write(*cfg)
}

func (f *fakeBackend) Remove(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.nodes, name)
	f.removed = append(f.removed, name)
	return nil
}

// readyRoutes are the fake API server's answers, with one ready node.
func readyRoutes() kubetest.Routes {
	r := kubetest.DefaultRoutes("uid-k3s")
	r["/api/v1/nodes"] = `{"kind":"NodeList","apiVersion":"v1","items":[
		{"metadata":{"name":"k3s-web","labels":{"node-role.kubernetes.io/control-plane":"true"}},
		 "status":{"conditions":[{"type":"Ready","status":"True"}]}}]}`
	return r
}

func setup(t *testing.T, o Options) (*provider, *fakeBackend) {
	t.Helper()
	stray := t.TempDir()
	t.Setenv("HOME", stray)
	t.Setenv("KUBECONFIG", filepath.Join(stray, "config"))
	t.Setenv("DOCKER_HOST", "tcp://stray.invalid:1")
	b := &fakeBackend{srv: kubetest.Start(t, readyRoutes()), nodes: map[string]*node{}}
	ep, problems := parseEndpoint(o.DockerHost)
	if problems != nil {
		t.Fatal(problems)
	}
	return newProvider(o, cluster.Settings{Owner: "me", StateDir: t.TempDir()}, ep, b), b
}

func TestNewChecksOptionsAndSettings(t *testing.T) {
	dir := t.TempDir()
	ok := cluster.Settings{Owner: "me", StateDir: dir}
	for name, tc := range map[string]struct {
		want string
		o    Options
		s    cluster.Settings
	}{
		"ssh":                      {o: Options{DockerHost: "ssh://me@box"}, s: ok, want: "want unix:// or tcp://"},
		"tcp without a port":       {o: Options{DockerHost: "tcp://box"}, s: ok, want: "want tcp://host:port"},
		"TLS on a socket":          {o: Options{TLSDir: dir}, s: ok, want: "only to a tcp:// endpoint"},
		"a relative TLS directory": {o: Options{DockerHost: "tcp://box:2376", TLSDir: "certs"}, s: ok, want: "not an absolute path"},
		"a component with a comma": {o: Options{Disable: []string{"traefik,servicelb"}}, s: ok, want: "not a component name"},
		"no state directory":       {s: cluster.Settings{Owner: "me"}, want: "needs a state directory"},
		"a relative state dir":     {s: cluster.Settings{Owner: "me", StateDir: "state"}, want: "not an absolute path"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := New(tc.o, tc.s)
			var oe *cluster.OptionsError
			if !errors.As(err, &oe) || !strings.Contains(strings.Join(oe.Problems, "; "), tc.want) {
				t.Errorf("New: %v, want an OptionsError saying %q", err, tc.want)
			}
		})
	}
	if _, err := New(Options{}, cluster.Settings{StateDir: dir}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("New with no owner: %v, want ErrNoOwner", err)
	}
	if _, err := New(Options{DockerHost: "tcp://box:2376", Disable: []string{"traefik"}}, ok); err != nil {
		t.Errorf("New with good options: %v", err)
	}
}

// The API server is reached at the docker endpoint's host: loopback for a
// local socket, the daemon's own host for a remote one, where it must also
// be published beyond loopback and named in the certificate.
func TestTheAPIServerIsWhereTheDaemonIs(t *testing.T) {
	for host, want := range map[string]struct {
		apiHost, bind string
	}{
		"":                             {loopback, loopback},
		"unix:///run/user/docker.sock": {loopback, loopback},
		"tcp://10.0.0.5:2376":          {"10.0.0.5", anyAddress},
		"tcp://build.example.dev:2375": {"build.example.dev", anyAddress},
	} {
		ep, problems := parseEndpoint(host)
		if problems != nil {
			t.Fatalf("%q: %v", host, problems)
		}
		p := newProvider(Options{}, cluster.Settings{Owner: "me"}, ep, nil)
		s := p.spec("web")
		if ep.apiHost != want.apiHost || s.Bind != want.bind || !slices.Contains(s.Args, "--tls-san="+want.apiHost) {
			t.Errorf("%q: apiHost %q, bind %q, args %q; want %q published on %q and in the certificate",
				host, ep.apiHost, s.Bind, s.Args, want.apiHost, want.bind)
		}
	}
}

// Docker picks the host port as the container starts: none is chosen
// beforehand, which two clusters made at once could both choose.
func TestDockerPicksTheAPIServersPort(t *testing.T) {
	opts := createOptions(createSpec{Name: "web", Image: Image, Bind: loopback}, netip.MustParseAddr("10.214.0.2"), nil)
	bindings := opts.HostConfig.PortBindings[network.MustParsePort(apiPort)]
	if len(bindings) != 1 || bindings[0].HostPort != "" || bindings[0].HostIP.String() != loopback {
		t.Errorf("port bindings = %+v, want one on %s with no host port", bindings, loopback)
	}
	ports := network.PortMap{network.MustParsePort(apiPort): {{HostIP: netip.MustParseAddr(loopback), HostPort: "41234"}}}
	if p, err := publishedPort(ports); err != nil || p != 41234 {
		t.Errorf("publishedPort = %d, %v; want 41234", p, err)
	}
	if _, err := publishedPort(network.PortMap{}); err == nil {
		t.Error("publishedPort of an unpublished container succeeded")
	}
}

func TestEnsureCreatesAndConnects(t *testing.T) {
	p, b := setup(t, Options{})
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "web"}})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != "me" || info.ID != "uid-k3s" ||
		info.Capabilities.LoadBalancer != cluster.LoadBalancerProvided {
		t.Errorf("info = %+v", info)
	}
	if len(b.created) != 1 || b.created[0].Image != Image || b.created[0].Owner != "me" {
		t.Errorf("created %+v, want one cluster from the pinned image", b.created)
	}
	// Again: it is this caller's, so it is returned, not made twice.
	if info, err = p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "web"}}); err != nil || info.Created {
		t.Errorf("second Ensure = %+v, %v", info, err)
	}
	if len(b.created) != 1 {
		t.Errorf("created %d clusters, want 1", len(b.created))
	}
}

func TestWithoutServiceLBNoLoadBalancerIsOffered(t *testing.T) {
	p, b := setup(t, Options{Disable: []string{"servicelb"}})
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "web"}})
	if err != nil {
		t.Fatal(err)
	}
	if info.Capabilities.LoadBalancer != cluster.LoadBalancerNone ||
		!slices.Contains(b.created[0].Args, "--disable=servicelb") {
		t.Errorf("capabilities %+v, args %q", info.Capabilities, b.created[0].Args)
	}
}

// The record is written before docker is asked, so a creation that fails
// halfway leaves a cluster Delete removes.
func TestAFailedCreateIsStillDeletable(t *testing.T) {
	p, b := setup(t, Options{})
	b.createErr = errors.New("the daemon went away")
	ref := cluster.Ref{Name: "web"}
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: ref}); err == nil {
		t.Fatal("Ensure succeeded with a failing create")
	}
	if owner, err := p.owner("web"); err != nil || owner != "me" {
		t.Fatalf("record after a failed create: %q, %v", owner, err)
	}
	if err := p.Delete(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.removed, []string{"web"}) {
		t.Errorf("removed %q, want the half-made cluster", b.removed)
	}
	if _, err := os.Stat(p.dir("web")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the record survived Delete: %v", err)
	}
}

func TestAnotherOwnersClusterIsRefusedUnlessAdopted(t *testing.T) {
	p, b := setup(t, Options{})
	b.nodes["web"] = &node{ID: "id-web", Running: true, APIPort: b.port()}
	ref := cluster.Ref{Name: "web"}
	var no *cluster.NotOwnedError
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: ref}); !errors.As(err, &no) {
		t.Errorf("Ensure of an unowned cluster: %v, want NotOwnedError", err)
	}
	if err := p.Delete(t.Context(), ref); !errors.As(err, &no) {
		t.Errorf("Delete of an unowned cluster: %v, want NotOwnedError", err)
	}
	if len(b.removed) != 0 {
		t.Fatalf("removed %q from a cluster that is not ours", b.removed)
	}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref, Adopt: true})
	if err != nil || info.Owner != "me" || info.Created {
		t.Fatalf("adopting: %+v, %v", info, err)
	}
	if err := p.Delete(t.Context(), ref); err != nil || !slices.Equal(b.removed, []string{"web"}) {
		t.Errorf("Delete after adopting: %v, removed %q", err, b.removed)
	}
}

func TestDeleteOfAMissingCluster(t *testing.T) {
	p, b := setup(t, Options{})
	if err := p.Delete(t.Context(), cluster.Ref{Name: "gone"}); err != nil || len(b.removed) != 0 {
		t.Errorf("Delete with no record and no cluster: %v, removed %q", err, b.removed)
	}
}

func TestAStoppedClusterIsNotFound(t *testing.T) {
	p, b := setup(t, Options{})
	b.nodes["web"] = &node{ID: "id-web"}
	if _, err := p.Lookup(t.Context(), cluster.Ref{Name: "web"}); !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("Lookup of a stopped cluster: %v, want ErrNotFound", err)
	}
}

func TestNamesDockerWouldRefuseAreRefused(t *testing.T) {
	for _, n := range []string{"", "Web", "-web", "web/api", "..", "web_api", strings.Repeat("a", 64)} {
		if err := checkName(cluster.Ref{Name: n}); err == nil {
			t.Errorf("checkName(%q) succeeded", n)
		}
	}
	for _, n := range []string{"web", "web-2", "a"} {
		if err := checkName(cluster.Ref{Name: n}); err != nil {
			t.Errorf("checkName(%q): %v", n, err)
		}
	}
}

func TestTheKubeconfigNamesTheClusterWhereItIsReached(t *testing.T) {
	p, b := setup(t, Options{})
	raw, err := b.Kubeconfig(t.Context(), "id")
	if err != nil {
		t.Fatal(err)
	}
	kc, err := rewriteKubeconfig(raw, "web", "10.0.0.5", 41234)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(kc)
	if err != nil {
		t.Fatal(err)
	}
	cl := cfg.Clusters["web"]
	if cfg.CurrentContext != "web" || len(cfg.Contexts) != 1 || cl == nil ||
		cl.Server != "https://10.0.0.5:41234" || len(cl.CertificateAuthorityData) == 0 {
		t.Errorf("kubeconfig = %s", kc)
	}
	if _, err := rewriteKubeconfig(raw, "web", "10.0.0.5", 0); err == nil {
		t.Error("a kubeconfig for an unpublished port was made")
	}
	insecure, _ := clientcmd.Load(raw) //nolint:errcheck // loaded above
	insecure.Clusters["default"].InsecureSkipTLSVerify = true
	insecure.Clusters["default"].CertificateAuthorityData = nil
	b2, _ := clientcmd.Write(*insecure) //nolint:errcheck // a loaded config writes
	if _, err := rewriteKubeconfig(b2, "web", loopback, 41234); err == nil {
		t.Error("a kubeconfig that skips TLS verification was accepted")
	}
	_ = p
}
