// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/kind"
	"github.com/blairham/cluster-providers/vcluster"
)

// realEnv turns on the test that makes a real kind cluster and a virtual
// cluster on it. It needs a container runtime and minutes, so it runs in
// CI's kind job, not in `make test`.
const realEnv = "CLUSTER_PROVIDERS_REAL_VCLUSTER"

func TestRealVClusterOnKind(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("set " + realEnv + "=1 to make a real kind cluster and a virtual cluster on it")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", filepath.Join(home, "config"))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()
	settings := cluster.Settings{Owner: "conformance", StateDir: t.TempDir()}

	host, err := kind.New(kind.Options{}, settings)
	if err != nil {
		t.Fatal(err)
	}
	hostRef := cluster.Ref{Name: "cp-vc-host"}
	t.Cleanup(func() {
		if derr := host.Delete(context.WithoutCancel(t.Context()), hostRef); derr != nil {
			t.Errorf("cleanup: %v", derr)
		}
	})
	if _, err = host.Ensure(ctx, cluster.Request{Ref: hostRef}); err != nil {
		t.Fatal(err)
	}

	p, err := vcluster.New(host, hostRef, vcluster.Options{Timeout: 8 * time.Minute}, settings)
	if err != nil {
		t.Fatal(err)
	}
	ref := cluster.Ref{Name: "dev"}
	info, err := p.Ensure(ctx, cluster.Request{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != "conformance" || info.Host == nil {
		t.Errorf("info = %+v", info)
	}

	s, err := p.Open(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{}); err != nil {
		t.Errorf("reaching the virtual cluster through a verified port-forward: %v", err)
	}
	if cerr := s.Close(); cerr != nil {
		t.Error(cerr)
	}

	if err = p.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Lookup(ctx, ref); err != nil && !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("after Delete, Lookup = %v", err)
	}
}
