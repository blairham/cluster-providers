// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package conformance_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/conformance"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/kind"
)

// TestRealConformance runs the suite against kind, which creates, and
// against existing pointed at a kind cluster, which does not. Another
// owner's kind cluster is the unowned one for both.
func TestRealConformance(t *testing.T) {
	if os.Getenv("CLUSTER_PROVIDERS_REAL_KIND") == "" {
		t.Skip("set CLUSTER_PROVIDERS_REAL_KIND=1 to run the suite on real kind clusters")
	}
	dir := isolate(t)
	state := filepath.Join(dir, "state")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()

	other, err := kind.New(kind.Options{}, cluster.Settings{Owner: "someone-else", StateDir: state})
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

	t.Run("kind", func(t *testing.T) {
		conformance.Provider(t, conformance.Harness{
			Driver:   kind.Driver(),
			Options:  &kind.Options{},
			Ref:      cluster.Ref{Name: "cp-conformance"},
			Unowned:  theirs,
			Settings: cluster.Settings{Owner: "conformance", StateDir: state},
		})
	})

	t.Run("existing", func(t *testing.T) {
		s, oerr := other.Open(ctx, theirs)
		if oerr != nil {
			t.Fatal(oerr)
		}
		defer func() { _ = s.Close() }()
		kc, kerr := s.Kubeconfig(ctx)
		if kerr != nil {
			t.Fatal(kerr)
		}
		cfg, lerr := clientcmd.Load(kc)
		if lerr != nil {
			t.Fatal(lerr)
		}
		path := filepath.Join(dir, "existing-config")
		if werr := os.WriteFile(path, kc, 0o600); werr != nil {
			t.Fatal(werr)
		}
		ref := cluster.Ref{Name: cfg.CurrentContext}
		conformance.Provider(t, conformance.Harness{
			Driver:   existing.Driver(),
			Options:  &existing.Options{Kubeconfig: path},
			Ref:      ref,
			Unowned:  ref,
			Settings: cluster.Settings{Owner: "conformance"},
		})
	})
}
