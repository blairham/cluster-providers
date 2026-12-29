// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/blairham/stack-spec/engine"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/session"
	"github.com/blairham/cluster-providers/plugin/serve"
)

// kubeconfig is what every fake session hands out; nothing dials it.
const kubeconfig = `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://127.0.0.1:1"}}]
users: [{name: u, user: {token: t}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
current-context: c
`

// servePlugin serves the fake plugin the binary is named for, when the
// runtime launched this test binary through a link in a test's directory,
// and reports whether it did.
func servePlugin() bool {
	switch filepath.Base(os.Args[0]) {
	case "vcluster":
		serve.Provider(vclusterDriver{})
	case "probe":
		serve.Addon(probeDriver{})
	case "misnamed":
		serve.Addon(misnamedDriver{})
	case "credential":
		credential()
	case "compose":
		serveEngine()
	default:
		return false
	}
	return true
}

// credentialToken is what the exec credential plugin hands out.
const credentialToken = "exec-token"

// credential is a kubeconfig exec credential plugin: it records the process
// that ran it in the log its kubeconfig entry names, and prints a token.
func credential() {
	f, err := os.OpenFile(os.Getenv("RUNTIME_TEST_CREDENTIAL_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, _ = fmt.Fprintln(f, os.Getppid()) //nolint:errcheck // a test's log
		_ = f.Close()                        //nolint:errcheck // a test's log
	}
	out := map[string]any{
		"apiVersion": "client.authentication.k8s.io/v1",
		"kind":       "ExecCredential",
		"status":     map[string]any{"token": credentialToken},
	}
	_ = json.NewEncoder(os.Stdout).Encode(out) //nolint:errcheck // nothing to report to
}

// memDriver is a compiled-in provider keeping its clusters in memory.
type memDriver struct{ st *memStore }

type memOptions struct {
	Size string `yaml:"size"`
}

type memStore struct {
	clusters map[string]string // name -> owner
	log      []string
	mu       sync.Mutex
}

func newMem() memDriver { return memDriver{st: &memStore{clusters: map[string]string{}}} }

func (memDriver) Name() string { return "mem" }

func (memDriver) Options() any { return &memOptions{} }

func (d memDriver) Open(_ context.Context, options any, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, _ := options.(*memOptions)
	if o == nil {
		o = &memOptions{}
	}
	return &memProvider{st: d.st, size: o.Size, owner: s.Owner}, nil
}

type memProvider struct {
	cluster.NoGrants
	st    *memStore
	size  string
	owner string
}

func (*memProvider) Name() string { return "mem" }

func (p *memProvider) info(name string, created bool) *cluster.Info {
	return &cluster.Info{
		Ref: cluster.Ref{Name: name}, Provider: "mem", ID: "mem-" + name + "-" + p.size,
		Owner: p.st.clusters[name], Created: created,
	}
}

func (p *memProvider) Lookup(_ context.Context, ref cluster.Ref) (*cluster.Info, error) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	if _, ok := p.st.clusters[ref.Name]; !ok {
		return nil, &cluster.NotFoundError{Provider: "mem", Ref: ref}
	}
	return p.info(ref.Name, false), nil
}

func (p *memProvider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	cluster.Report(ctx, cluster.Event{Source: "mem", Op: cluster.OpEnsure, Message: "ensuring " + req.Ref.Name})
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	owner, ok := p.st.clusters[req.Ref.Name]
	switch {
	case !ok:
		p.st.clusters[req.Ref.Name] = p.owner
		p.st.log = append(p.st.log, "create "+req.Ref.Name)
		return p.info(req.Ref.Name, true), nil
	case owner != p.owner && !req.Adopt:
		return nil, &cluster.NotOwnedError{Provider: "mem", Ref: req.Ref, Owner: owner}
	}
	p.st.clusters[req.Ref.Name] = p.owner
	return p.info(req.Ref.Name, false), nil
}

func (p *memProvider) Delete(_ context.Context, ref cluster.Ref) error {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	if p.st.clusters[ref.Name] != p.owner {
		return nil
	}
	delete(p.st.clusters, ref.Name)
	p.st.log = append(p.st.log, "delete "+ref.Name)
	return nil
}

func (p *memProvider) Open(_ context.Context, ref cluster.Ref) (cluster.Session, error) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	if _, ok := p.st.clusters[ref.Name]; !ok {
		return nil, &cluster.NotFoundError{Provider: "mem", Ref: ref}
	}
	return session.New(engine.Cluster{Provider: "mem", Name: ref.Name, ID: "mem-" + ref.Name},
		[]byte(kubeconfig), cluster.Capabilities{}), nil
}

func (p *memProvider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	i, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &cluster.Description{Info: *i}, nil
}

func (s *memStore) has(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.clusters[name]
	return ok
}

// vclusterDriver is the layered plugin: a virtual cluster per name on the
// caller's host, which it reaches back across the connection.
type vclusterDriver struct{}

type vclusterOptions struct {
	Exposure string `yaml:"exposure"`
}

func (vclusterDriver) Name() string { return cluster.VClusterLayer() }

func (vclusterDriver) Options() any { return &vclusterOptions{} }

func (vclusterDriver) Open(context.Context, any, cluster.Settings) (cluster.Provider, error) {
	return nil, errors.New("the vcluster layer needs a host")
}

func (vclusterDriver) OpenOn(
	_ context.Context, host cluster.Provider, hostRef cluster.Ref, options any, s cluster.Settings,
) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, _ := options.(*vclusterOptions)
	if o == nil {
		o = &vclusterOptions{}
	}
	return &vclusterProvider{host: host, hostRef: hostRef, exposure: o.Exposure, owner: s.Owner}, nil
}

type vclusterProvider struct {
	cluster.NoGrants
	host     cluster.Provider
	hostRef  cluster.Ref
	exposure string
	owner    string
}

func (*vclusterProvider) Name() string { return cluster.VClusterLayer() }

func (p *vclusterProvider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	h, err := p.host.Lookup(ctx, p.hostRef)
	if err != nil {
		return nil, err
	}
	return &cluster.Info{
		Ref: ref, Provider: "vcluster", Owner: p.owner, Host: h,
		ID: "vc-" + ref.Name + "-" + p.exposure + "-on-" + h.ID,
	}, nil
}

func (p *vclusterProvider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	i, err := p.Lookup(ctx, req.Ref)
	if err != nil {
		return nil, err
	}
	if p.exposure == "slot" {
		// A slot is claimed on the host's API server: reach it, from this
		// plugin process, through the host session the caller serves.
		if err := p.reachHost(ctx); err != nil {
			return nil, fmt.Errorf("claiming a slot: %w", err)
		}
	}
	i.Created = true
	return i, nil
}

func (p *vclusterProvider) reachHost(ctx context.Context) error {
	hs, err := p.host.Open(ctx, p.hostRef)
	if err != nil {
		return err
	}
	defer func() { _ = hs.Close() }() //nolint:errcheck // the call has its answer
	cfg, err := cluster.RESTConfig(ctx, hs)
	if err != nil {
		return err
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return err
	}
	_, err = kube.Discovery().ServerVersion()
	return err
}

func (*vclusterProvider) Delete(context.Context, cluster.Ref) error { return nil }

func (p *vclusterProvider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	i, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	return session.New(engine.Cluster{Provider: "vcluster", Name: ref.Name, ID: i.ID},
		[]byte(kubeconfig), cluster.Capabilities{Layered: true}), nil
}

func (p *vclusterProvider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	i, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &cluster.Description{Info: *i}, nil
}

// probeDriver is an add-on plugin with outputs.
type probeDriver struct{}

type probeOptions struct {
	Prefix string `yaml:"prefix"`
}

func (probeDriver) Name() string { return "probe" }

func (probeDriver) Options() any { return &probeOptions{} }

func (probeDriver) Open(_ context.Context, options any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, _ := options.(*probeOptions)
	if o == nil || o.Prefix == "" {
		o = &probeOptions{Prefix: "probe."}
	}
	return &probe{prefix: o.Prefix}, nil
}

type probe struct{ prefix string }

func (*probe) Name() string { return "probe" }

func (p *probe) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	cluster.Report(ctx, cluster.Event{Source: "probe", Op: cluster.OpInstall, Message: "probing " + s.Cluster().Name})
	return &addon.Status{
		Installed: true, Ready: true, Version: "v1",
		Endpoints: []addon.Endpoint{{Name: "web", Namespace: "probe", Service: "probe", Port: 8080}},
	}, nil
}

func (p *probe) Status(context.Context, cluster.Session) (*addon.Status, error) {
	return &addon.Status{Installed: true, Ready: true, Version: "v1"}, nil
}

func (*probe) Uninstall(context.Context, cluster.Session) error { return nil }

func (p *probe) Outputs(context.Context) (*addon.Outputs, error) {
	return &addon.Outputs{Prefix: p.prefix, Values: map[string]string{p.prefix + "url": "http://probe"}}, nil
}

// misnamedDriver is served at cluster/addon/misnamed but calls itself
// something else.
type misnamedDriver struct{ probeDriver }

func (misnamedDriver) Name() string { return "other" }

// noteDriver is a compiled-in add-on that records what it was asked to do.
type noteDriver struct{ log *[]string }

type noteOptions struct {
	Text string `yaml:"text"`
}

func (noteDriver) Name() string { return "note" }

func (noteDriver) Options() any { return &noteOptions{} }

func (d noteDriver) Open(_ context.Context, options any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, _ := options.(*noteOptions)
	return &note{log: d.log, text: o.Text}, nil
}

type note struct {
	log  *[]string
	text string
}

func (*note) Name() string { return "note" }

func (n *note) Install(_ context.Context, s cluster.Session) (*addon.Status, error) {
	*n.log = append(*n.log, "install "+n.text+" on "+s.Cluster().Name)
	return &addon.Status{Installed: true, Ready: true}, nil
}

// Status says installed when the log's latest call for this note on this
// cluster is an install, as a real add-on finds its objects.
func (n *note) Status(_ context.Context, s cluster.Session) (*addon.Status, error) {
	suffix := " " + n.text + " on " + s.Cluster().Name
	for i := len(*n.log) - 1; i >= 0; i-- {
		switch (*n.log)[i] {
		case "install" + suffix:
			return &addon.Status{Installed: true, Ready: true}, nil
		case "uninstall" + suffix:
			return &addon.Status{}, nil
		}
	}
	return &addon.Status{}, nil
}

func (n *note) Uninstall(_ context.Context, s cluster.Session) error {
	*n.log = append(*n.log, "uninstall "+n.text+" on "+s.Cluster().Name)
	return nil
}
