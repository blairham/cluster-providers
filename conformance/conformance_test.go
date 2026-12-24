// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package conformance_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/conformance"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/internal/kubetest"
	"github.com/blairham/cluster-providers/internal/session"
)

func isolate(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("KUBECONFIG", filepath.Join(dir, "absent"))
	return dir
}

// TestExistingConforms runs the suite against the existing provider and a
// fake API server: the provider that cannot create.
func TestExistingConforms(t *testing.T) {
	dir := isolate(t)
	srv := kubetest.Start(t, kubetest.DefaultRoutes("uid-1"))
	path := filepath.Join(dir, "config")
	if err := os.WriteFile(path, srv.Kubeconfig("web"), 0o600); err != nil {
		t.Fatal(err)
	}
	conformance.Provider(t, conformance.Harness{
		Driver:   existing.Driver(),
		Options:  &existing.Options{Kubeconfig: path},
		Ref:      cluster.Ref{Name: "web"},
		Unowned:  cluster.Ref{Name: "web"},
		Settings: cluster.Settings{Owner: "conformance"},
	})
}

// TestACreatingProviderConforms runs the suite against an in-memory provider
// that creates clusters, all served by one fake API server.
func TestACreatingProviderConforms(t *testing.T) {
	isolate(t)
	conformance.Provider(t, memoryHarness(t, ""))
}

// brokenEnv names the flaw TestBrokenProviderHelper gives the provider.
const brokenEnv = "CONFORMANCE_BROKEN"

// TestBrokenProvidersFail shows the suite can fail: each flawed provider
// runs it in a child process, which must fail the step the flaw breaks.
func TestBrokenProvidersFail(t *testing.T) {
	for flaw, step := range map[string]string{
		"lookup-creates":   "LookupMissing",
		"ensure-recreates": "Ensure",
		"delete-any":       "Unowned",
		"adopts":           "Unowned",
		"keeps-deleted":    "Delete",
	} {
		t.Run(flaw, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBrokenProviderHelper$", "-test.v")
			cmd.Env = []string{brokenEnv + "=" + flaw, "HOME=" + t.TempDir()}
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("the suite passed a provider whose flaw is %s:\n%s", flaw, out)
			}
			if !strings.Contains(string(out), "--- FAIL: TestBrokenProviderHelper/"+step) {
				t.Errorf("the suite did not fail %s:\n%s", step, out)
			}
		})
	}
}

func TestBrokenProviderHelper(t *testing.T) {
	flaw := os.Getenv(brokenEnv)
	if flaw == "" {
		t.Skip("run by TestBrokenProvidersFail")
	}
	isolate(t)
	conformance.Provider(t, memoryHarness(t, flaw))
}

func memoryHarness(t *testing.T, flaw string) conformance.Harness {
	t.Helper()
	srv := kubetest.Start(t, kubetest.DefaultRoutes("uid-1"))
	st := &state{srv: srv, flaw: flaw, owners: map[string]string{"theirs": "someone-else"}}
	return conformance.Harness{
		Driver:   memDriver{st: st},
		Unowned:  cluster.Ref{Name: "theirs"},
		Settings: cluster.Settings{Owner: "conformance"},
	}
}

type state struct {
	srv    *kubetest.Server
	owners map[string]string
	flaw   string
	mu     sync.Mutex
}

type memDriver struct{ st *state }

func (memDriver) Name() string { return "memory" }
func (memDriver) Options() any { return nil }

func (d memDriver) Open(_ context.Context, _ any, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &memProvider{NoGrants: cluster.NoGrants{Provider: "memory"}, st: d.st, owner: s.Owner}, nil
}

type memProvider struct {
	cluster.NoGrants
	st    *state
	owner string
}

func (*memProvider) Name() string { return "memory" }

func (p *memProvider) info(name, owner string) *cluster.Info {
	return &cluster.Info{Ref: cluster.Ref{Name: name}, Provider: "memory", ID: "id-" + name, Owner: owner}
}

func (p *memProvider) Lookup(_ context.Context, ref cluster.Ref) (*cluster.Info, error) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	owner, ok := p.st.owners[ref.Name]
	if !ok {
		if p.st.flaw == "lookup-creates" {
			p.st.owners[ref.Name] = ""
		}
		return nil, &cluster.NotFoundError{Provider: "memory", Ref: ref}
	}
	return p.info(ref.Name, owner), nil
}

func (p *memProvider) Ensure(_ context.Context, req cluster.Request) (*cluster.Info, error) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	owner, ok := p.st.owners[req.Ref.Name]
	switch {
	case !ok:
		p.st.owners[req.Ref.Name] = p.owner
		i := p.info(req.Ref.Name, p.owner)
		i.Created = true
		return i, nil
	case owner != p.owner && !req.Adopt && p.st.flaw != "adopts":
		return nil, &cluster.NotOwnedError{Provider: "memory", Ref: req.Ref, Owner: owner}
	}
	i := p.info(req.Ref.Name, owner)
	i.Created = p.st.flaw == "ensure-recreates"
	return i, nil
}

func (p *memProvider) Delete(_ context.Context, ref cluster.Ref) error {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	owner, ok := p.st.owners[ref.Name]
	switch {
	case !ok:
		return nil
	case owner != p.owner && p.st.flaw != "delete-any":
		return &cluster.NotOwnedError{Provider: "memory", Ref: ref, Owner: owner}
	case p.st.flaw == "keeps-deleted":
		return nil
	}
	delete(p.st.owners, ref.Name)
	return nil
}

func (p *memProvider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	if _, err := p.Lookup(ctx, ref); err != nil {
		return nil, err
	}
	cl := engine.Cluster{Provider: "memory", Name: ref.Name, ID: "id-" + ref.Name}
	return session.New(cl, p.st.srv.Kubeconfig(ref.Name), cluster.Capabilities{}), nil
}

func (p *memProvider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	i, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &cluster.Description{
		Server: p.st.srv.URL, Version: "v1.33.0", Info: *i,
		Nodes: []cluster.Node{{Name: "cp", Roles: []string{"control-plane"}}},
	}, nil
}
