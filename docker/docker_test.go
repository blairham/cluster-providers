// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/conformance"
	"github.com/blairham/cluster-providers/docker"
	"github.com/blairham/cluster-providers/internal/dockertest"
)

var settings = cluster.Settings{Owner: "test"}

// dockerEndpoint is s's endpoint; s must be a docker session.
func dockerEndpoint(t *testing.T, s cluster.Session) (engine.DockerEndpoint, error) {
	t.Helper()
	ds, ok := s.(engine.DockerSession)
	if !ok {
		t.Fatalf("the session is %T, not an engine.DockerSession", s)
	}
	return ds.Docker(t.Context())
}

func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	// The process's own DOCKER_HOST must never be read: point it at
	// nothing, so a provider that read it would fail to connect.
	t.Setenv("DOCKER_HOST", "unix:///nonexistent/process.sock")
	return dir
}

// writeTLS writes d's PEM material to files and returns their paths.
func writeTLS(t *testing.T, dir string, d *dockertest.Daemon, names [3]string) docker.TLS {
	t.Helper()
	paths := docker.TLS{}
	for i, b := range [][]byte{d.Endpoint.TLS.CA, d.Endpoint.TLS.Cert, d.Endpoint.TLS.Key} {
		p := filepath.Join(dir, names[i])
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		switch i {
		case 0:
			paths.CA = p
		case 1:
			paths.Cert = p
		default:
			paths.Key = p
		}
	}
	return paths
}

func TestConformsOnAUnixSocket(t *testing.T) {
	isolate(t)
	d := dockertest.Unix(t)
	conformance.Provider(t, conformance.Harness{
		Driver:   docker.Driver(),
		Options:  &docker.Options{Host: d.Endpoint.Host},
		Ref:      cluster.Ref{Name: "default"},
		Unowned:  cluster.Ref{Name: "default"},
		Settings: settings,
	})
}

func TestConformsOverTLS(t *testing.T) {
	dir := isolate(t)
	d := dockertest.TLS(t)
	conformance.Provider(t, conformance.Harness{
		Driver: docker.Driver(),
		Options: &docker.Options{
			Host: d.Endpoint.Host, Name: "remote",
			TLS: writeTLS(t, dir, d, [3]string{"ca", "cert", "key"}),
		},
		Ref:      cluster.Ref{Name: "remote"},
		Unowned:  cluster.Ref{Name: "remote"},
		Settings: settings,
	})
}

func TestTheEndpointComesFromTheSettingsEnv(t *testing.T) {
	dir := isolate(t)
	d := dockertest.TLS(t)
	writeTLS(t, dir, d, [3]string{"ca.pem", "cert.pem", "key.pem"})
	s := settings
	s.Env = []string{"DOCKER_HOST=" + d.Endpoint.Host, "DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=" + dir}
	p, err := docker.Driver().Open(t.Context(), &docker.Options{}, s)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := p.Open(t.Context(), cluster.Ref{})
	if err != nil {
		t.Fatalf("Open through DOCKER_HOST and DOCKER_CERT_PATH: %v", err)
	}
	ep, err := dockerEndpoint(t, sess)
	if err != nil || ep.Host != d.Endpoint.Host || ep.TLS == nil || string(ep.TLS.Key) != string(d.Endpoint.TLS.Key) {
		t.Errorf("endpoint %+v, %v", ep, err)
	}
	if sess.Cluster().Name != docker.DefaultName() || sess.Cluster().ID != d.ID {
		t.Errorf("cluster %+v", sess.Cluster())
	}

	// The options win over the environment.
	u := dockertest.Unix(t)
	p, err = docker.Driver().Open(t.Context(), &docker.Options{Host: u.Endpoint.Host}, cluster.Settings{
		Owner: "test", Env: []string{"DOCKER_HOST=tcp://127.0.0.1:1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := p.Lookup(t.Context(), cluster.Ref{}); err != nil || info.ID != u.ID {
		t.Errorf("Lookup with Host set over DOCKER_HOST = %+v, %v", info, err)
	}
	if u.Requests.Load() == 0 {
		t.Error("the daemon the options name was never asked")
	}
}

func TestOptionsAreChecked(t *testing.T) {
	dir := isolate(t)
	cases := map[string]struct {
		o    docker.Options
		want string
		env  []string
	}{
		"ssh":                 {o: docker.Options{Host: "ssh://user@host"}, want: `"ssh"`},
		"npipe":               {o: docker.Options{Host: "npipe:////./pipe/docker_engine"}, want: `"npipe"`},
		"plain tcp elsewhere": {o: docker.Options{Host: "tcp://203.0.113.7:2375"}, want: "needs tls"},
		"relative tls file": {
			o:    docker.Options{Host: "tcp://h:2376", TLS: docker.TLS{CA: "ca.pem"}},
			want: "not an absolute path",
		},
		"missing tls file": {
			o:    docker.Options{Host: "tcp://h:2376", TLS: docker.TLS{CA: filepath.Join(dir, "nope")}},
			want: "tls.ca",
		},
		"cert without key": {
			o:    docker.Options{Host: "tcp://h:2376", TLS: docker.TLS{Cert: filepath.Join(dir, "c")}},
			want: "both cert and key",
		},
		"verify without a path": {
			env:  []string{"DOCKER_HOST=tcp://h:2376", "DOCKER_TLS_VERIFY=1"},
			want: "DOCKER_CERT_PATH is not",
		},
		"relative cert path env": {
			env:  []string{"DOCKER_TLS_VERIFY=1", "DOCKER_CERT_PATH=certs"},
			want: "not an absolute path",
		},
		"ssh from the env": {env: []string{"DOCKER_HOST=ssh://user@host"}, want: `"ssh"`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := docker.Driver().Open(t.Context(), &c.o, cluster.Settings{Owner: "test", Env: c.env})
			var oe *cluster.OptionsError
			if !errors.As(err, &oe) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Open = %v, want an options error naming %q", err, c.want)
			}
		})
	}
	// Plain tcp on this machine is allowed: it does not cross the network.
	if _, err := docker.Driver().Open(t.Context(), &docker.Options{Host: "tcp://127.0.0.1:2375"}, settings); err != nil {
		t.Errorf("plain tcp to loopback: %v", err)
	}
	if _, err := docker.Driver().
		Open(t.Context(), &docker.Options{}, cluster.Settings{}); !errors.Is(
		err,
		cluster.ErrNoOwner,
	) {
		t.Errorf("no owner: %v", err)
	}
}

func TestItAttachesAndOwnsNothing(t *testing.T) {
	isolate(t)
	d := dockertest.Unix(t)
	p, err := docker.Driver().Open(t.Context(), &docker.Options{Host: d.Endpoint.Host}, settings)
	if err != nil {
		t.Fatal(err)
	}
	if got := cluster.SessionKindOf(docker.Driver()); got != engine.SessionDocker {
		t.Errorf("SessionKindOf = %q", got)
	}
	other := cluster.Ref{Name: "other"}
	if _, err = p.Lookup(t.Context(), other); !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("Lookup of another name = %v, want not found", err)
	}
	var ue *cluster.UnsupportedError
	if _, err = p.Ensure(t.Context(), cluster.Request{Ref: other}); !errors.As(err, &ue) {
		t.Errorf("Ensure of another name = %v, want unsupported", err)
	}
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "default"}})
	if err != nil || info.Created || info.Owner != "" {
		t.Errorf("Ensure of the daemon = %+v, %v: want it found, not created, unowned", info, err)
	}
	if err = p.Delete(t.Context(), cluster.Ref{}); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Delete of the daemon = %v, want not owned", err)
	}
	if err = p.Delete(t.Context(), other); err != nil {
		t.Errorf("Delete of another name = %v, want nil", err)
	}
	// A session's endpoint is a copy.
	s, err := p.Open(t.Context(), cluster.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := dockerEndpoint(t, s)
	if err != nil || ep.Host != d.Endpoint.Host || ep.TLS != nil {
		t.Errorf("endpoint %+v, %v", ep, err)
	}
}

// realEnv runs TestRealDockerConforms against the machine's daemon at
// docker.DefaultHost(), with neither options nor environment naming it, so
// it is also the test of that default; CI sets it.
const realEnv = "CLUSTER_PROVIDERS_REAL_DOCKER"

func TestRealDockerConforms(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip(realEnv + " is not set")
	}
	conformance.Provider(t, conformance.Harness{
		Driver:   docker.Driver(),
		Options:  &docker.Options{},
		Ref:      cluster.Ref{Name: "default"},
		Unowned:  cluster.Ref{Name: "default"},
		Settings: settings,
	})
}
