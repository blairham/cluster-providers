// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package runtime_test

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/runtime"
)

// realPluginsEnv names a directory holding plugin binaries built from
// plugins/<name>, each named after its plugin. CI builds them.
const realPluginsEnv = "CLUSTER_PROVIDERS_REAL_PLUGINS"

// dirSource finds a plugin's binary in a directory by its name, the last
// segment of its address, as a dev override would.
type dirSource struct{ dir string }

func (s dirSource) Plugin(_ context.Context, address string) (string, error) {
	p := filepath.Join(s.dir, path.Base(address))
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("plugin %s: %w", address, err)
	}
	return p, nil
}

// TestRealVClusterPluginOnRealHosts layers a virtual cluster, from the
// vcluster plugin, on a real kind host (the compiled-in provider) and on a
// real k3s host (the k3s plugin), through the runtime, and reaches the
// virtual cluster's API server. CI only.
func TestRealVClusterPluginOnRealHosts(t *testing.T) {
	dir := os.Getenv(realPluginsEnv)
	if dir == "" {
		t.Skip("set " + realPluginsEnv + " to a directory of built plugins to run against real docker")
	}
	for _, host := range []string{"kind", "k3s"} {
		t.Run(host, func(t *testing.T) { realVClusterOn(t, dir, host) })
	}
}

func realVClusterOn(t *testing.T, dir, host string) {
	t.Helper()
	rt, err := runtime.New(runtime.Options{
		Tool: "runtime-real", Owner: "runtime-real", StateDir: t.TempDir(),
		Plugins: dirSource{dir: dir}, Stderr: os.Stderr,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() }) //nolint:errcheck // the test is over
	reg := backends.NewRegistry()
	if err = reg.AddEngine(backends.Entry{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	plugins := []string{"cluster/provider/vcluster"}
	if host == "k3s" {
		plugins = append(plugins, "cluster/provider/k3s")
	}
	if err = rt.AddTo(t.Context(), reg, plugins...); err != nil {
		t.Fatalf("AddTo: %v", err)
	}
	src := "defaults:\n  engine: web\n  cluster: { provider: " + host + " }\n  vcluster: { exposure: { type: port-forward } }\n"
	file, err := backends.Decode("backends.yaml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	r, err := backends.Resolve(backends.Input{Project: file}, reg)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	env, err := rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "vc-real", Host: "runtime-real-" + host})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	t.Cleanup(func() {
		if derr := env.Down(context.Background(), runtime.Down{Delete: true, DeleteHost: true}); derr != nil {
			t.Errorf("Down: %v", derr)
		}
	})
	if env.Info.Provider != "vcluster" || env.HostInfo == nil || env.HostInfo.Provider != host {
		t.Errorf("info %+v on host %+v, want a vcluster on %s", env.Info, env.HostInfo, host)
	}
	if !env.Session.Capabilities().Layered {
		t.Error("the session is not layered")
	}
	cfg, err := cluster.RESTConfig(t.Context(), env.Session)
	if err != nil {
		t.Fatal(err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kube.Discovery().ServerVersion(); err != nil {
		t.Errorf("reaching the virtual cluster's API server: %v", err)
	}
}
