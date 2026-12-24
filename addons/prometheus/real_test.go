// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package prometheus_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/addons/prometheus"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/kind"
)

// realEnv turns on the test that installs the add-on on a real kind cluster.
const realEnv = "CLUSTER_PROVIDERS_REAL_ADDONS"

func TestRealPrometheusOnKind(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("set " + realEnv + "=1 to install the add-on on a real kind cluster")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", filepath.Join(home, "config"))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()

	p, err := kind.New(kind.Options{}, cluster.Settings{Owner: "conformance", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ref := cluster.Ref{Name: "cp-prometheus"}
	t.Cleanup(func() {
		if derr := p.Delete(context.WithoutCancel(t.Context()), ref); derr != nil {
			t.Errorf("cleanup: %v", derr)
		}
	})
	if _, err = p.Ensure(ctx, cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	s, err := p.Open(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	opts := prometheus.Options{Owner: "conformance"}
	a := prometheus.New(opts)
	st, err := a.Install(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Ready || st.Version != prometheus.Version() {
		t.Errorf("status = %+v", st)
	}
	if _, err = a.Install(ctx, s); err != nil {
		t.Errorf("a second Install: %v", err)
	}

	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// cAdvisor's container CPU arrives within a few scrapes.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		raw, qerr := c.CoreV1().
			RESTClient().
			Get().
			AbsPath(prometheus.QueryPath(opts)).
			Param("query", "container_cpu_usage_seconds_total").
			DoRaw(ctx)
		var resp struct {
			Data struct{ Result []json.RawMessage } `json:"data"`
		}
		if qerr == nil && json.Unmarshal(raw, &resp) == nil && len(resp.Data.Result) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no container CPU series: %v %s", qerr, raw)
		}
		time.Sleep(5 * time.Second)
	}

	if err = a.Uninstall(ctx, s); err != nil {
		t.Fatal(err)
	}
	if st, err = a.Status(ctx, s); err != nil || st.Installed {
		t.Errorf("after Uninstall: %+v, %v", st, err)
	}
}
