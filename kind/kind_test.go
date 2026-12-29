// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kind

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kubetest"
)

// fakeBackend stands in for the kind library. Every cluster it knows is
// served by one fake API server.
type fakeBackend struct {
	t        *testing.T
	srv      *kubetest.Server
	onCreate func(name string, c createConfig, kubeconfigPath string) error
	gate     chan struct{}
	clusters []string
	created  []string
	deleted  []string
	mu       sync.Mutex
}

func (f *fakeBackend) List() ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.clusters), nil
}

func (f *fakeBackend) KubeConfig(name string) ([]byte, error) {
	return f.srv.Kubeconfig("kind-" + name), nil
}

func (f *fakeBackend) Create(name string, c createConfig, kubeconfigPath string) error {
	if f.onCreate != nil {
		if err := f.onCreate(name, c, kubeconfigPath); err != nil {
			return err
		}
	}
	if f.gate != nil {
		<-f.gate
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clusters = append(f.clusters, name)
	f.created = append(f.created, name)
	return nil
}

func (f *fakeBackend) ListNodes(name string) ([]string, error) {
	return []string{name + "-control-plane", name + "-worker"}, nil
}

func (f *fakeBackend) Delete(name, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clusters = slices.DeleteFunc(f.clusters, func(n string) bool { return n == name })
	f.deleted = append(f.deleted, name)
	return nil
}

func setup(t *testing.T, existing ...string) (*provider, *fakeBackend) {
	t.Helper()
	stray := t.TempDir()
	t.Setenv("HOME", stray)
	t.Setenv("KUBECONFIG", filepath.Join(stray, "config"))
	b := &fakeBackend{t: t, srv: kubetest.Start(t, kubetest.DefaultRoutes("uid-kind")), clusters: existing}
	p := newProvider(Options{}, cluster.Settings{Owner: "me", StateDir: t.TempDir()}, b, newFakeContainers())
	return p, b
}

func TestNewChecksOptionsAndSettings(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		o Options
		s cluster.Settings
	}{
		{Options{Runtime: "lxc"}, cluster.Settings{Owner: "me", StateDir: dir}},
		{Options{Workers: -1}, cluster.Settings{Owner: "me", StateDir: dir}},
		{Options{Mounts: []Mount{{HostPath: "relative"}}}, cluster.Settings{Owner: "me", StateDir: dir}},
		{Options{Mounts: []Mount{{HostPath: "/src", ContainerPath: "src"}}}, cluster.Settings{Owner: "me", StateDir: dir}},
		{Options{Ports: []Port{{HostPort: 0, ContainerPort: 30080}}}, cluster.Settings{Owner: "me", StateDir: dir}},
		{Options{Ports: []Port{{HostPort: 8080, ContainerPort: 70000}}}, cluster.Settings{Owner: "me", StateDir: dir}},
		{
			Options{Ports: []Port{{HostPort: 8080, ContainerPort: 30080, Protocol: "SCTP"}}},
			cluster.Settings{Owner: "me", StateDir: dir},
		},
		{
			Options{Ports: []Port{{HostPort: 8080, ContainerPort: 30080, ListenAddress: "localhost"}}},
			cluster.Settings{Owner: "me", StateDir: dir},
		},
		{
			Options{
				Ports: []Port{{HostPort: 8080, ContainerPort: 30080}, {HostPort: 8080, ContainerPort: 30081, Protocol: "tcp"}},
			},
			cluster.Settings{Owner: "me", StateDir: dir},
		},
		{Options{}, cluster.Settings{Owner: "me"}},
		{Options{}, cluster.Settings{Owner: "me", StateDir: "relative"}},
	}
	for _, c := range cases {
		var bad *cluster.OptionsError
		if _, err := New(c.o, c.s); !errors.As(err, &bad) {
			t.Errorf("New(%+v, %+v) = %v, want an *OptionsError", c.o, c.s, err)
		}
	}
	if _, err := New(Options{}, cluster.Settings{StateDir: dir}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v, want ErrNoOwner", err)
	}
	if _, err := New(
		Options{Runtime: RuntimePodman, Workers: 2},
		cluster.Settings{Owner: "me", StateDir: dir},
	); err != nil {
		t.Errorf("good options: %v", err)
	}
}

func TestLookupOfAMissingClusterIsNotFoundAndCreatesNothing(t *testing.T) {
	p, b := setup(t)
	_, err := p.Lookup(t.Context(), cluster.Ref{Name: "dev"})
	if !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
	if len(b.created) != 0 {
		t.Error("Lookup created a cluster")
	}
	if _, err := os.Stat(p.dir("dev")); !errors.Is(err, os.ErrNotExist) {
		t.Error("Lookup wrote a record")
	}
}

func TestEnsureRecordsOwnershipBeforeCreating(t *testing.T) {
	p, b := setup(t)
	b.onCreate = func(name string, _ createConfig, kubeconfigPath string) error {
		owner, err := p.owner(name)
		if err != nil || owner != "me" {
			t.Errorf("at create, the record reads %q, %v; want it written first", owner, err)
		}
		if filepath.Dir(kubeconfigPath) != p.dir(name) {
			t.Errorf("kubeconfig goes to %q, not under the state directory", kubeconfigPath)
		}
		return nil
	}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != "me" || info.ID != "uid-kind" {
		t.Errorf("info = %+v, want created, owned by me, ID uid-kind", info)
	}

	// Again: idempotent, nothing created.
	info, err = p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil || info.Created {
		t.Errorf("second Ensure = %+v, %v; want the same cluster, not created", info, err)
	}
	if len(b.created) != 1 {
		t.Errorf("created %d times, want once", len(b.created))
	}
}

func TestEnsureRefusesAnUnownedClusterUnlessAdopting(t *testing.T) {
	p, b := setup(t, "theirs")
	var no *cluster.NotOwnedError
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "theirs"}}); !errors.As(err, &no) {
		t.Fatalf("got %v, want a *NotOwnedError", err)
	}
	if owner, _ := p.owner("theirs"); owner != "" {
		t.Error("a refused Ensure marked the cluster")
	}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "theirs"}, Adopt: true})
	if err != nil || info.Owner != "me" || info.Created {
		t.Errorf("adopting = %+v, %v; want owned by me, not created", info, err)
	}
	if len(b.created) != 0 {
		t.Error("adopting created a cluster")
	}
}

func TestDeleteRemovesOnlyWhatItOwns(t *testing.T) {
	p, b := setup(t, "theirs")
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "mine"}}); err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "theirs"}); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Delete(theirs) = %v, want ErrNotOwned", err)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "mine"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(b.deleted, []string{"mine"}) {
		t.Errorf("deleted %v, want only mine", b.deleted)
	}
	if _, err := os.Stat(p.dir("mine")); !errors.Is(err, os.ErrNotExist) {
		t.Error("the record outlived the cluster")
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "mine"}); err != nil {
		t.Errorf("deleting a missing cluster: %v, want nil", err)
	}
}

func TestACanceledCreateIsStillOwnedAndDeletable(t *testing.T) {
	p, b := setup(t)
	b.gate = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() {
		_, err := p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: "dev"}})
		errc <- err
	}()
	// Wait for the record, which comes before create starts.
	for deadline := time.Now().Add(5 * time.Second); ; {
		if owner, _ := p.owner("dev"); owner == "me" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the record never appeared")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("Ensure = %v, want context.Canceled at once", err)
	}
	close(b.gate) // the library finishes on its own
	for deadline := time.Now().Add(5 * time.Second); ; {
		if names, _ := b.List(); slices.Contains(names, "dev") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the create never finished")
		}
		time.Sleep(time.Millisecond)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "dev"}); err != nil {
		t.Errorf("deleting the half-made cluster: %v", err)
	}
}

func TestNamesAreChecked(t *testing.T) {
	p, _ := setup(t)
	for _, n := range []string{"", "a/b", ".."} {
		var bad *cluster.OptionsError
		if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: n}}); !errors.As(err, &bad) {
			t.Errorf("Ensure(%q) = %v, want an *OptionsError", n, err)
		}
	}
}

func TestOpenAndDescribe(t *testing.T) {
	p, _ := setup(t)
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	sess, err := p.Open(t.Context(), cluster.Ref{Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	if c := sess.Cluster(); c.Provider != "kind" || c.Name != "dev" || c.ID != "uid-kind" {
		t.Errorf("Cluster() = %+v", c)
	}
	if _, rerr := cluster.RESTConfig(t.Context(), sess); rerr != nil {
		t.Errorf("the session's kubeconfig: %v", rerr)
	}
	d, err := p.Describe(t.Context(), cluster.Ref{Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Version != "v1.33.0" || len(d.Nodes) != 2 || d.Details[0].Value != "docker" {
		t.Errorf("description = %+v", d)
	}
}

// A kind session names its node containers (cluster.NodeAccess), so a
// consumer can load images into them or run a container beside them.
func TestSessionNamesItsNodes(t *testing.T) {
	p, _ := setup(t)
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	sess, err := p.Open(t.Context(), cluster.Ref{Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	na, ok := sess.(cluster.NodeAccess)
	if !ok {
		t.Fatal("a kind session offers no NodeAccess")
	}
	n, err := na.Nodes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if n.Runtime != "docker" || n.Network != "kind" ||
		!slices.Equal(n.Names, []string{"dev-control-plane", "dev-worker"}) {
		t.Errorf("Nodes = %+v", n)
	}
}

// The same host port may be published once per protocol and per address.
func TestNewAcceptsDistinctPorts(t *testing.T) {
	o := Options{Ports: []Port{
		{HostPort: 4566, ContainerPort: 30566},
		{HostPort: 4566, ContainerPort: 30566, Protocol: "UDP"},
		{HostPort: 4566, ContainerPort: 30567, ListenAddress: "0.0.0.0"},
	}}
	if _, err := New(o, cluster.Settings{Owner: "me", StateDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
}

// Ports reach the cluster the provider asks the kind library for, on the
// control-plane node only, on 127.0.0.1 and TCP unless told otherwise.
func TestEnsurePublishesPorts(t *testing.T) {
	p, b := setup(t)
	p.opts.Ports = []Port{
		{HostPort: 4566, ContainerPort: 30566},
		{HostPort: 5353, ContainerPort: 30053, Protocol: "udp", ListenAddress: "0.0.0.0"},
	}
	p.opts.Workers = 1
	var got createConfig
	b.onCreate = func(_ string, c createConfig, _ string) error { got = c; return nil }
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Ports, p.opts.Ports) {
		t.Fatalf("created with ports %+v", got.Ports)
	}
	pm := portMappings(got.Ports)
	want := []v1alpha4.PortMapping{
		{HostPort: 4566, ContainerPort: 30566, ListenAddress: "127.0.0.1", Protocol: v1alpha4.PortMappingProtocolTCP},
		{HostPort: 5353, ContainerPort: 30053, ListenAddress: "0.0.0.0", Protocol: v1alpha4.PortMappingProtocolUDP},
	}
	if !slices.Equal(pm, want) {
		t.Errorf("kind port mappings = %+v, want %+v", pm, want)
	}
}

// Mounts reach the cluster the provider asks the kind library for, on
// every node, a host path meaning the same on the node unless told
// otherwise.
func TestEnsureMountsHostDirectories(t *testing.T) {
	p, b := setup(t)
	p.opts.Mounts = []Mount{{HostPath: "/src"}, {HostPath: "/data", ContainerPath: "/mnt/data", ReadOnly: true}}
	p.opts.Workers = 1
	var got createConfig
	b.onCreate = func(_ string, c createConfig, _ string) error { got = c; return nil }
	if _, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Mounts, p.opts.Mounts) {
		t.Fatalf("created with mounts %+v", got.Mounts)
	}
	em := extraMounts(got.Mounts)
	if len(em) != 2 || em[0].ContainerPath != "/src" || em[1].ContainerPath != "/mnt/data" || !em[1].Readonly {
		t.Errorf("kind mounts = %+v", em)
	}
}
