// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package k3s_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/conformance"
	"github.com/blairham/cluster-providers/k3s"
)

// realEnv turns on the tests that make real k3s clusters. They need docker
// and minutes, so they run in CI's real-cluster job, not in `make test`.
const realEnv = "CLUSTER_PROVIDERS_REAL_K3S"

// TestRealConformance runs the suite against k3s, with another owner's k3s
// cluster as the unowned one, and checks that the caller's kubeconfig is not
// touched.
func TestRealConformance(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("set " + realEnv + "=1 to make real k3s clusters")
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

	state := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()
	other, err := k3s.New(k3s.Options{}, cluster.Settings{Owner: "someone-else", StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	theirs := cluster.Ref{Name: "cp-theirs"}
	t.Cleanup(func() {
		if derr := other.Delete(context.WithoutCancel(t.Context()), theirs); derr != nil {
			t.Errorf("cleanup: %v", derr)
		}
	})
	if _, err = other.Ensure(ctx, cluster.Request{Ref: theirs}); err != nil {
		t.Fatal(err)
	}

	conformance.Provider(t, conformance.Harness{
		Driver:   k3s.Driver(),
		Options:  &k3s.Options{},
		Ref:      cluster.Ref{Name: "cp-conformance"},
		Unowned:  theirs,
		Settings: cluster.Settings{Owner: "conformance", StateDir: state},
	})

	got, err := os.ReadFile(userKC)
	if err != nil || !bytes.Equal(got, orig) {
		t.Errorf("the caller's kubeconfig changed: %q, %v", got, err)
	}
}
