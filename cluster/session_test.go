// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
)

type kubeconfigSession struct {
	kc []byte
}

func (s kubeconfigSession) Cluster() engine.Cluster {
	return engine.Cluster{Provider: "fake", Name: "c", ID: "1"}
}

func (s kubeconfigSession) Kubeconfig(context.Context) ([]byte, error) { return s.kc, nil }

func (kubeconfigSession) Capabilities() cluster.Capabilities { return cluster.Capabilities{} }

func (kubeconfigSession) Host() (cluster.Session, bool) { return nil, false }

func (kubeconfigSession) Names() cluster.NameMap { return nil }

func (kubeconfigSession) Close() error { return nil }

func kubeconfig(server string, insecure bool) []byte {
	skip := ""
	if insecure {
		skip = "\n    insecure-skip-tls-verify: true"
	}
	return []byte(`apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: ` + server + skip + `
contexts:
- name: c
  context: {cluster: c, user: u}
users:
- name: u
  user: {token: t}
current-context: c
`)
}

// isolate points HOME and KUBECONFIG at a kubeconfig naming another server,
// so any read of them shows up in the result.
func isolate(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	stray := filepath.Join(dir, "stray")
	if err := os.WriteFile(stray, kubeconfig("https://stray.example.dev", false), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", dir)
	t.Setenv("KUBECONFIG", stray)
}

func TestRESTConfigReadsOnlyTheSession(t *testing.T) {
	isolate(t)
	cfg, err := cluster.RESTConfig(t.Context(), kubeconfigSession{kubeconfig("https://api.example.dev:6443", false)})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "https://api.example.dev:6443" {
		t.Errorf("Host = %q, want the session's server", cfg.Host)
	}
	if cfg.WarningHandler == nil {
		t.Error("warnings would go to standard error")
	}
}

func TestRESTConfigRefusesSkipVerify(t *testing.T) {
	isolate(t)
	_, err := cluster.RESTConfig(t.Context(), kubeconfigSession{kubeconfig("https://api.example.dev", true)})
	if !errors.Is(err, cluster.ErrInsecure) {
		t.Errorf("got %v, want ErrInsecure", err)
	}
}

func TestRESTConfigRefusesAnEmptyKubeconfig(t *testing.T) {
	isolate(t)
	if _, err := cluster.RESTConfig(t.Context(), kubeconfigSession{nil}); err == nil {
		t.Error("an empty kubeconfig was accepted (and something else may have been read)")
	}
}
