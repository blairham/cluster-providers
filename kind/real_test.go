// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kind_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/kind"
)

// realEnv turns on the tests that make a real kind cluster. They need a
// container runtime and minutes, so they run in CI's kind job, not in
// `make test`.
const realEnv = "CLUSTER_PROVIDERS_REAL_KIND"

// TestRealCluster creates, opens and deletes a real kind cluster, and checks
// that neither the caller's kubeconfig nor anything outside the state
// directory is touched.
func TestRealCluster(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("set " + realEnv + "=1 to make a real kind cluster")
	}
	home := t.TempDir()
	userKC := filepath.Join(home, ".kube", "config")
	if err := os.MkdirAll(filepath.Dir(userKC), 0o700); err != nil {
		t.Fatal(err)
	}
	orig := []byte("apiVersion: v1\nkind: Config\ncurrent-context: mine\n")
	if err := os.WriteFile(userKC, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", userKC)

	// A host directory every node mounts, with a file in it to find there.
	shared := t.TempDir()
	if err := os.WriteFile(filepath.Join(shared, "probe"), []byte("mounted"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := kind.New(
		kind.Options{Mounts: []kind.Mount{{HostPath: shared}}},
		cluster.Settings{Owner: "conformance", StateDir: t.TempDir()},
	)
	if err != nil {
		t.Fatal(err)
	}
	ref := cluster.Ref{Name: "cp-real"}
	t.Cleanup(func() {
		// t.Context is canceled before cleanups run.
		if xerr := p.Delete(context.WithoutCancel(t.Context()), ref); xerr != nil {
			t.Errorf("cleanup: %v", xerr)
		}
	})

	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != "conformance" || info.ID == "" {
		t.Errorf("info = %+v", info)
	}

	sess, err := p.Open(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := cluster.RESTConfig(t.Context(), sess)
	if err != nil {
		t.Fatal(err)
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, xerr := c.Discovery().ServerVersion(); xerr != nil {
		t.Errorf("reaching the cluster: %v", xerr)
	}
	// The session names the node containers, and each mounts the directory.
	na, ok := sess.(cluster.NodeAccess)
	if !ok {
		t.Fatal("a kind session offers no NodeAccess")
	}
	n, err := na.Nodes(t.Context())
	if err != nil || len(n.Names) == 0 {
		t.Fatalf("Nodes = %+v, %v", n, err)
	}
	for _, node := range n.Names {
		out, xerr := exec.CommandContext(t.Context(), n.Runtime, "exec", node, "cat", filepath.Join(shared, "probe")).Output()
		if xerr != nil || string(out) != "mounted" {
			t.Errorf("node %s reads %q, %v from the mounted directory", node, out, xerr)
		}
	}
	if xerr := sess.Close(); xerr != nil {
		t.Error(xerr)
	}

	if xerr := p.Delete(t.Context(), ref); xerr != nil {
		t.Fatal(xerr)
	}
	if _, xerr := p.Lookup(t.Context(), ref); !errors.Is(xerr, cluster.ErrNotFound) {
		t.Errorf("after Delete, Lookup = %v, want ErrNotFound", xerr)
	}
	got, err := os.ReadFile(userKC)
	if err != nil || !bytes.Equal(got, orig) {
		t.Errorf("the caller's kubeconfig changed: %q, %v", got, err)
	}
}
