// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubeconfig_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/blairham/cluster-providers/kube/kubeconfig"
)

// isolate points HOME and KUBECONFIG into a temporary directory, so a stray
// read of the real ones is caught rather than served, and returns it.
func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv("KUBECONFIG", filepath.Join(dir, "home", "missing"))
	return dir
}

func TestDefaultDir(t *testing.T) {
	isolate(t)
	for _, tc := range []struct {
		want string
		env  []string
	}{
		{"/state/tool/kubeconfig", []string{"HOME=/home/a", "XDG_STATE_HOME=/state"}},
		{"/home/a/.local/state/tool/kubeconfig", []string{"HOME=/home/a"}},
		{"/home/a/.local/state/tool/kubeconfig", []string{"HOME=/home/a", "XDG_STATE_HOME=relative"}},
		{"/home/a/.local/state/tool/kubeconfig", []string{"HOME=/home/a", "XDG_STATE_HOME="}},
		{"/home/b/.local/state/tool/kubeconfig", []string{"HOME=/home/a", "HOME=/home/b", "NOEQUALS"}},
	} {
		got, err := kubeconfig.DefaultDir(tc.env, "tool")
		if err != nil || got != filepath.FromSlash(tc.want) {
			t.Errorf("DefaultDir(%v) = %q, %v, want %q", tc.env, got, err, tc.want)
		}
	}
	var se *kubeconfig.StateDirError
	if _, err := kubeconfig.DefaultDir([]string{"HOME="}, "tool"); !errors.As(err, &se) {
		t.Errorf("no home: err = %v, want *StateDirError", err)
	}
	var ne *kubeconfig.NameError
	if _, err := kubeconfig.DefaultDir([]string{"HOME=/home/a"}, "../tool"); !errors.As(err, &ne) {
		t.Errorf("bad tool: err = %v, want *NameError", err)
	}
}

func TestStore(t *testing.T) {
	s := kubeconfig.Store{Dir: filepath.Join(isolate(t), "state", "kubeconfig")}
	if _, err := s.Read("web"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Read of a missing entry = %v, want fs.ErrNotExist", err)
	}
	if err := s.Remove("web"); err != nil {
		t.Fatalf("Remove of a missing entry: %v", err)
	}
	if err := s.Write("web", []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := s.Write("web", []byte("two")); err != nil {
		t.Fatal(err)
	}
	got, err := s.Read("web")
	if err != nil || string(got) != "two" {
		t.Fatalf("Read = %q, %v", got, err)
	}
	p, err := s.Path("web")
	if err != nil || filepath.Dir(p) != s.Dir {
		t.Fatalf("Path = %q, %v", p, err)
	}
	mode(t, p, 0o600)
	mode(t, s.Dir, 0o700|fs.ModeDir)
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{".lock", filepath.Base(p)}) {
		t.Errorf("the store holds %v: a temporary file was left behind", names)
	}
	if err = s.Remove("web"); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Remove left %s: %v", p, err)
	}
}

func TestStoreRefusesBadNames(t *testing.T) {
	s := kubeconfig.Store{Dir: isolate(t)}
	for _, name := range []string{"", ".", "..", "../web", "a/b", `a\b`, ".hidden", "-flag", "a b", strings.Repeat("a", 254)} {
		var ne *kubeconfig.NameError
		if err := s.Write(name, nil); !errors.As(err, &ne) {
			t.Errorf("Write(%q) = %v, want *NameError", name, err)
		}
		if _, err := s.Path(name); !errors.As(err, &ne) {
			t.Errorf("Path(%q) = %v, want *NameError", name, err)
		}
	}
	if _, err := (kubeconfig.Store{}).Path("web"); err == nil {
		t.Error("a store without a directory gave a path")
	}
}

func TestStoreWritesConcurrently(t *testing.T) {
	s := kubeconfig.Store{Dir: isolate(t)}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := s.Write("web", fmt.Appendf(nil, "content %02d", i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got, err := s.Read("web")
	if err != nil || !strings.HasPrefix(string(got), "content ") || len(got) != len("content 00") {
		t.Errorf("Read = %q, %v", got, err)
	}
}

func mode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode() != want {
		t.Errorf("%s mode = %v, want %v", path, fi.Mode(), want)
	}
}

// source is a kubeconfig as a provider makes one: one context, its cluster
// and user, all named after the cluster's own default names.
func source(server, token string) []byte {
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters["default"] = &clientcmdapi.Cluster{Server: server, CertificateAuthorityData: []byte("ca")}
	cfg.AuthInfos["default"] = &clientcmdapi.AuthInfo{Token: token}
	cfg.Contexts["default"] = &clientcmdapi.Context{Cluster: "default", AuthInfo: "default", Namespace: "web"}
	cfg.CurrentContext = "default"
	b, err := clientcmd.Write(*cfg)
	if err != nil {
		panic(err)
	}
	return b
}

// existing is a kubeconfig file the user already has, with an extension
// that must survive.
func existing(t *testing.T, path string) {
	t.Helper()
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters["mine"] = &clientcmdapi.Cluster{Server: "https://mine.example.dev"}
	cfg.AuthInfos["mine"] = &clientcmdapi.AuthInfo{Token: "mine"}
	cfg.Contexts["mine"] = &clientcmdapi.Context{Cluster: "mine", AuthInfo: "mine"}
	cfg.CurrentContext = "mine"
	cfg.Extensions["example.dev/keep"] = &runtime.Unknown{Raw: []byte(`{"keep":true}`)}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) *clientcmdapi.Config {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(b)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestExportMergesAndKeepsTheRest(t *testing.T) {
	path := filepath.Join(isolate(t), "kube", "config")
	existing(t, path)
	if err := kubeconfig.Export(
		path,
		source("https://a.example.dev", "a"),
		kubeconfig.ExportOptions{Context: "env-a"},
	); err != nil {
		t.Fatal(err)
	}
	if err := kubeconfig.Export(
		path,
		source("https://b.example.dev", "b"),
		kubeconfig.ExportOptions{Context: "env-b"},
	); err != nil {
		t.Fatal(err)
	}
	cfg := read(t, path)
	if cfg.CurrentContext != "mine" {
		t.Errorf("current context = %q, want it unchanged", cfg.CurrentContext)
	}
	if cfg.Extensions["example.dev/keep"] == nil || cfg.Clusters["mine"] == nil || cfg.Contexts["mine"] == nil ||
		cfg.AuthInfos["mine"] == nil {
		t.Errorf("the existing entries were not kept: %+v", cfg)
	}
	for env, server := range map[string]string{"env-a": "https://a.example.dev", "env-b": "https://b.example.dev"} {
		c := cfg.Contexts[env]
		if c == nil || c.Cluster != env || c.AuthInfo != env || c.Namespace != "web" {
			t.Fatalf("context %s = %+v", env, c)
		}
		if cfg.Clusters[env].Server != server || string(cfg.Clusters[env].CertificateAuthorityData) != "ca" {
			t.Errorf("cluster %s = %+v", env, cfg.Clusters[env])
		}
	}
	if cfg.AuthInfos["env-a"].Token != "a" || cfg.AuthInfos["env-b"].Token != "b" {
		t.Error("the users were mixed up")
	}
	if _, ok := cfg.Contexts["default"]; ok {
		t.Error("the source's own context name leaked in")
	}
	mode(t, path, 0o600)
}

func TestExportReplacesAndSetsCurrent(t *testing.T) {
	path := filepath.Join(isolate(t), "config")
	existing(t, path)
	opts := kubeconfig.ExportOptions{Context: "env", SetCurrent: true}
	if err := kubeconfig.Export(path, source("https://a.example.dev", "a"), opts); err != nil {
		t.Fatal(err)
	}
	if err := kubeconfig.Export(path, source("https://b.example.dev", "b"), opts); err != nil {
		t.Fatal(err)
	}
	cfg := read(t, path)
	if cfg.CurrentContext != "env" || cfg.Clusters["env"].Server != "https://b.example.dev" ||
		cfg.AuthInfos["env"].Token != "b" {
		t.Errorf("config = %+v", cfg)
	}
	if len(cfg.Contexts) != 2 || len(cfg.Clusters) != 2 || len(cfg.AuthInfos) != 2 {
		t.Errorf(
			"entries = %d contexts, %d clusters, %d users; want 2 of each",
			len(cfg.Contexts),
			len(cfg.Clusters),
			len(cfg.AuthInfos),
		)
	}
}

func TestExportKeepsTheSourceNameAndCreatesTheFile(t *testing.T) {
	path := filepath.Join(isolate(t), "new", "config")
	if err := kubeconfig.Export(path, source("https://a.example.dev", "a"), kubeconfig.ExportOptions{}); err != nil {
		t.Fatal(err)
	}
	cfg := read(t, path)
	if cfg.Contexts["default"] == nil || cfg.CurrentContext != "" {
		t.Errorf("config = %+v", cfg)
	}
	mode(t, path, 0o600)
	mode(t, filepath.Dir(path), 0o700|fs.ModeDir)
}

func TestExportRefusesToTakeAnotherContextsEntries(t *testing.T) {
	path := filepath.Join(isolate(t), "config")
	existing(t, path)
	// "mine" is the cluster and user of the context "mine" only, so exporting
	// a context of that name replaces all three.
	opts := kubeconfig.ExportOptions{Context: "mine"}
	if err := kubeconfig.Export(path, source("https://a.example.dev", "a"), opts); err != nil {
		t.Fatal(err)
	}
	// A second context that refers to them makes it a conflict.
	cfg := read(t, path)
	if cfg.Clusters["mine"].Server != "https://a.example.dev" {
		t.Fatalf("cluster mine = %+v", cfg.Clusters["mine"])
	}
	cfg.Contexts["other"] = &clientcmdapi.Context{Cluster: "mine", AuthInfo: "mine"}
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatal(err)
	}
	var ce *kubeconfig.ConflictError
	err := kubeconfig.Export(path, source("https://b.example.dev", "b"), opts)
	if !errors.As(err, &ce) || ce.Name != "mine" || ce.Context != "other" {
		t.Fatalf("err = %v, want a *ConflictError naming other", err)
	}
	if got := read(t, path); got.Clusters["mine"].Server != "https://a.example.dev" {
		t.Errorf("the conflicting export changed the file: %+v", got.Clusters["mine"])
	}
}

func TestExportFollowsASymlink(t *testing.T) {
	dir := isolate(t)
	target := filepath.Join(dir, "target")
	existing(t, target)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skip(err)
	}
	if err := kubeconfig.Export(
		link,
		source("https://a.example.dev", "a"),
		kubeconfig.ExportOptions{Context: "env"},
	); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v", err)
	}
	if read(t, target).Contexts["env"] == nil {
		t.Error("the link's target was not changed")
	}
}

func TestExportRefusesAKubeconfigWithoutAContext(t *testing.T) {
	path := filepath.Join(isolate(t), "config")
	cfg := clientcmdapi.NewConfig()
	cfg.Contexts["a"] = &clientcmdapi.Context{Cluster: "a", AuthInfo: "a"}
	cfg.Contexts["b"] = &clientcmdapi.Context{Cluster: "b", AuthInfo: "b"}
	b, err := clientcmd.Write(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = kubeconfig.Export(path, b, kubeconfig.ExportOptions{}); err == nil {
		t.Error("two contexts and no current one were accepted")
	}
	cfg.CurrentContext = "a"
	if b, err = clientcmd.Write(*cfg); err != nil {
		t.Fatal(err)
	}
	if err = kubeconfig.Export(path, b, kubeconfig.ExportOptions{}); err == nil {
		t.Error("a context with no cluster was accepted")
	}
	if _, err = os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused export wrote the file: %v", err)
	}
}

func TestUnexport(t *testing.T) {
	path := filepath.Join(isolate(t), "config")
	existing(t, path)
	opts := kubeconfig.ExportOptions{Context: "env", SetCurrent: true}
	if err := kubeconfig.Export(path, source("https://a.example.dev", "a"), opts); err != nil {
		t.Fatal(err)
	}
	// A second context sharing the exported cluster keeps it alive.
	cfg := read(t, path)
	cfg.Contexts["shared"] = &clientcmdapi.Context{Cluster: "env", AuthInfo: "mine"}
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		t.Fatal(err)
	}
	if err := kubeconfig.Unexport(path, "env"); err != nil {
		t.Fatal(err)
	}
	cfg = read(t, path)
	if cfg.Contexts["env"] != nil || cfg.AuthInfos["env"] != nil {
		t.Errorf("the context or its user survived: %+v", cfg)
	}
	if cfg.Clusters["env"] == nil {
		t.Error("a cluster another context refers to was removed")
	}
	if cfg.CurrentContext != "" {
		t.Errorf("current context = %q, want none", cfg.CurrentContext)
	}
	if cfg.Contexts["mine"] == nil || cfg.Clusters["mine"] == nil {
		t.Error("an unrelated context was removed")
	}
	if err := kubeconfig.Unexport(path, "shared"); err != nil {
		t.Fatal(err)
	}
	if cfg = read(t, path); cfg.Clusters["env"] != nil || cfg.AuthInfos["mine"] == nil {
		t.Errorf("after the last reference: %+v", cfg)
	}
	if err := kubeconfig.Unexport(path, "never"); err != nil {
		t.Errorf("a missing context: %v", err)
	}
	if err := kubeconfig.Unexport(filepath.Join(filepath.Dir(path), "missing"), "env"); err != nil {
		t.Errorf("a missing file: %v", err)
	}
}

func TestExportsSerialize(t *testing.T) {
	path := filepath.Join(isolate(t), "config")
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			name := fmt.Sprintf("env-%d", i)
			if err := kubeconfig.Export(
				path,
				source("https://a.example.dev", name),
				kubeconfig.ExportOptions{Context: name},
			); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := len(read(t, path).Contexts); got != 10 {
		t.Errorf("%d contexts, want 10: an export was lost", got)
	}
}
