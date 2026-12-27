// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package client_test

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/blairham/cluster-providers/kube/client"
)

const kubeconfig = `apiVersion: v1
kind: Config
current-context: web
clusters:
- name: web
  cluster:
    server: https://api.example.dev:6443
%s
contexts:
- name: web
  context: {cluster: web, user: web}
users:
- name: web
  user:
%s
`

func config(cluster, user string) []byte {
	return fmt.Appendf(nil, kubeconfig, cluster, user)
}

func isolate(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KUBECONFIG", filepath.Join(dir, "missing"))
}

func TestFromKubeconfig(t *testing.T) {
	isolate(t)
	cfg, err := client.FromKubeconfig(config("", "    token: abc"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Host != "https://api.example.dev:6443" || cfg.BearerToken != "abc" {
		t.Errorf("config = %s %q", cfg.Host, cfg.BearerToken)
	}
	if _, ok := cfg.WarningHandler.(rest.NoWarnings); !ok {
		t.Errorf("warning handler = %T, want rest.NoWarnings", cfg.WarningHandler)
	}
}

func TestFromKubeconfigRefusesSkipVerify(t *testing.T) {
	isolate(t)
	_, err := client.FromKubeconfig(config("    insecure-skip-tls-verify: true", "    token: abc"))
	var ie *client.InsecureError
	if !errors.As(err, &ie) {
		t.Fatalf("err = %v, want *InsecureError", err)
	}
	if ie.Host != "https://api.example.dev:6443" {
		t.Errorf("host = %q", ie.Host)
	}
}

func TestFromKubeconfigAllowsExecPlugins(t *testing.T) {
	isolate(t)
	user := "    exec:\n      apiVersion: client.authentication.k8s.io/v1\n      command: example-credential\n" +
		"      interactiveMode: Never"
	cfg, err := client.FromKubeconfig(config("", user))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ExecProvider == nil || cfg.ExecProvider.Command != "example-credential" {
		t.Errorf("exec provider = %+v", cfg.ExecProvider)
	}
}

func TestFromKubeconfigRefusesGarbage(t *testing.T) {
	isolate(t)
	if _, err := client.FromKubeconfig([]byte("{not yaml")); err == nil {
		t.Error("garbage accepted")
	}
}
