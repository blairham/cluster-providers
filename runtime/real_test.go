// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package runtime_test

import (
	"context"
	"os"
	"testing"

	"github.com/blairham/stack-spec/backends"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/runtime"
)

// TestRealKindUpAndDown brings a kind backend up through the runtime's
// compiled-in providers, reaches its API server and deletes it, against
// real docker. CI only.
func TestRealKindUpAndDown(t *testing.T) {
	if os.Getenv("CLUSTER_PROVIDERS_REAL_KIND") == "" {
		t.Skip("set CLUSTER_PROVIDERS_REAL_KIND=1 to run against real docker")
	}
	rt, err := runtime.New(runtime.Options{Tool: "runtime-real", Owner: "runtime-real", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() }) //nolint:errcheck // the test is over
	reg := backends.NewRegistry()
	if err = reg.AddEngine(backends.Entry{Name: "web"}); err != nil {
		t.Fatal(err)
	}
	if err = rt.AddTo(t.Context(), reg); err != nil {
		t.Fatal(err)
	}
	r, err := backends.Resolve(backends.Input{Flags: &backends.Flags{Cluster: "kind", Engine: "web"}}, reg)
	if err != nil {
		t.Fatal(err)
	}
	env, err := rt.Up(t.Context(), runtime.Backend{Resolved: r, Name: "runtime-real"})
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	t.Cleanup(func() {
		if derr := env.Down(context.Background(), runtime.Down{Delete: true}); derr != nil {
			t.Errorf("Down: %v", derr)
		}
	})
	cfg, err := cluster.RESTConfig(t.Context(), env.Session)
	if err != nil {
		t.Fatal(err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kube.Discovery().ServerVersion(); err != nil {
		t.Errorf("reaching the API server: %v", err)
	}
}
