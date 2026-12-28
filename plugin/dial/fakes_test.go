// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dial_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
	"github.com/blairham/cluster-providers/internal/session"
	"github.com/blairham/cluster-providers/kind"
	"github.com/blairham/cluster-providers/plugin/serve"
)

// The test binary is its own plugin: launched with driverEnv set, it serves
// the driver that names instead of running tests.
const (
	driverEnv     = "DIAL_TEST_DRIVER"
	kubeconfigEnv = "DIAL_TEST_KUBECONFIG"
)

// servePlugin serves the driver driverEnv names, and reports whether it
// did.
func servePlugin() bool {
	switch os.Getenv(driverEnv) {
	case "memory":
		serve.Provider(&memDriver{st: &memState{owners: map[string]string{"theirs": "someone-else"}}})
	case "layer":
		serve.Provider(layerDriver{})
	case "daemon":
		serve.Provider(daemonDriver{})
	case "existing":
		serve.Provider(existing.Driver())
	case "kind":
		serve.Provider(kind.Driver())
	case "probe":
		serve.Addon(probeDriver{st: &probeState{installed: map[string]bool{}}})
	default:
		return false
	}
	return true
}

// kubeconfig is the fake API server's kubeconfig the parent wrote.
func kubeconfig() ([]byte, error) { return os.ReadFile(os.Getenv(kubeconfigEnv)) }

// memOptions are the memory provider's options.
type memOptions struct {
	Size  string   `yaml:"size"`
	Zones []string `yaml:"zones"`
}

// memDriver is an in-memory provider that creates clusters, grants roles,
// reports progress and offers node access.
type memDriver struct{ st *memState }

type memState struct {
	owners map[string]string
	grants []cluster.Grant
	mu     sync.Mutex
}

func (*memDriver) Name() string { return "memory" }
func (*memDriver) Options() any { return &memOptions{} }

func (d *memDriver) Open(_ context.Context, o any, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	opts, _ := o.(*memOptions)
	if opts != nil && opts.Size == "huge" {
		return nil, &cluster.OptionsError{Provider: "memory", Problems: []string{"size huge is too big"}}
	}
	return &memProvider{st: d.st, owner: s.Owner}, nil
}

type memProvider struct {
	st    *memState
	owner string
}

func (*memProvider) Name() string { return "memory" }

func (p *memProvider) info(name, owner string) *cluster.Info {
	return &cluster.Info{
		Ref:      cluster.Ref{Name: name},
		Provider: "memory",
		ID:       "id-" + name,
		Owner:    owner,
		Capabilities: cluster.Capabilities{
			WorkloadIdentity: &cluster.WorkloadIdentity{Request: cluster.IdentityByAssociation, FailMode: cluster.FailClosed},
		},
	}
}

func (p *memProvider) Lookup(_ context.Context, ref cluster.Ref) (*cluster.Info, error) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	owner, ok := p.st.owners[ref.Name]
	if !ok {
		return nil, &cluster.NotFoundError{Provider: "memory", Ref: ref}
	}
	return p.info(ref.Name, owner), nil
}

func (p *memProvider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	cluster.Report(
		ctx,
		cluster.Event{Source: "memory", Op: cluster.OpEnsure, Step: "create", Message: "making " + req.Ref.Name},
	)
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	owner, ok := p.st.owners[req.Ref.Name]
	switch {
	case !ok:
		p.st.owners[req.Ref.Name] = p.owner
		i := p.info(req.Ref.Name, p.owner)
		i.Created = true
		cluster.Report(
			ctx,
			cluster.Event{Source: "memory", Op: cluster.OpEnsure, Step: "create", Message: "made " + req.Ref.Name, Done: true},
		)
		return i, nil
	case owner != p.owner && !req.Adopt:
		return nil, &cluster.NotOwnedError{Provider: "memory", Ref: req.Ref, Owner: owner}
	}
	return p.info(req.Ref.Name, owner), nil
}

func (p *memProvider) Delete(_ context.Context, ref cluster.Ref) error {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	owner, ok := p.st.owners[ref.Name]
	switch {
	case !ok:
		return nil
	case owner != p.owner:
		return &cluster.NotOwnedError{Provider: "memory", Ref: ref, Owner: owner}
	}
	delete(p.st.owners, ref.Name)
	return nil
}

// memSession is a memory cluster's session, with node access.
type memSession struct{ *session.Session }

func (memSession) Nodes(context.Context) (*cluster.Nodes, error) {
	return &cluster.Nodes{Runtime: "docker", Network: "kind", Names: []string{"cp", "worker"}}, nil
}

func (p *memProvider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	i, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	kc, err := kubeconfig()
	if err != nil {
		return nil, err
	}
	cl := engine.Cluster{Provider: "memory", Name: ref.Name, ID: i.ID}
	return memSession{session.New(cl, kc, i.Capabilities)}, nil
}

func (p *memProvider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	i, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &cluster.Description{
		Server: "https://example.dev", Version: "v1.33.0", Info: *i,
		Nodes: []cluster.Node{{Name: "cp", Roles: []string{"control-plane"}}},
	}, nil
}

func (p *memProvider) Grant(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	if _, err := p.Lookup(ctx, ref); err != nil {
		return err
	}
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	if !slices.Contains(p.st.grants, g) {
		p.st.grants = append(p.st.grants, g)
	}
	return nil
}

func (p *memProvider) Revoke(_ context.Context, _ cluster.Ref, g cluster.Grant) error {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	p.st.grants = slices.DeleteFunc(p.st.grants, func(x cluster.Grant) bool { return x == g })
	return nil
}

func (p *memProvider) Grants(context.Context, cluster.Ref) ([]cluster.Grant, error) {
	p.st.mu.Lock()
	defer p.st.mu.Unlock()
	return slices.Clone(p.st.grants), nil
}

// layerDriver is a layered provider: each of its clusters is the host
// cluster under another name, and its pods are the host's "<name>-x-<vc>".
type layerDriver struct{}

func (layerDriver) Name() string { return "layer" }
func (layerDriver) Options() any { return nil }

func (layerDriver) Open(context.Context, any, cluster.Settings) (cluster.Provider, error) {
	return nil, &cluster.OptionsError{Provider: "layer", Problems: []string{"no host provider"}}
}

func (layerDriver) OpenOn(
	_ context.Context,
	host cluster.Provider,
	hostRef cluster.Ref,
	_ any,
	s cluster.Settings,
) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &layerProvider{NoGrants: cluster.NoGrants{Provider: "layer"}, host: host, hostRef: hostRef}, nil
}

type layerProvider struct {
	cluster.NoGrants
	host    cluster.Provider
	hostRef cluster.Ref
}

func (*layerProvider) Name() string { return "layer" }

func (p *layerProvider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	h, err := p.host.Lookup(ctx, p.hostRef)
	if err != nil {
		return nil, fmt.Errorf("the host: %w", err)
	}
	return &cluster.Info{
		Host:         h,
		Ref:          ref,
		Provider:     "layer",
		ID:           "vc-" + ref.Name,
		Capabilities: cluster.Capabilities{Layered: true},
	}, nil
}

func (p *layerProvider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	return p.Lookup(ctx, req.Ref)
}

func (*layerProvider) Delete(context.Context, cluster.Ref) error { return nil }

func (p *layerProvider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	hs, err := p.host.Open(ctx, p.hostRef)
	if err != nil {
		return nil, fmt.Errorf("the host: %w", err)
	}
	kc, err := hs.Kubeconfig(ctx)
	if err != nil {
		_ = hs.Close()
		return nil, err
	}
	cl := engine.Cluster{Provider: "layer", Name: ref.Name, ID: "vc-" + ref.Name}
	return session.New(cl, kc, cluster.Capabilities{Layered: true},
		session.WithHost(hs, layerNames{vc: ref.Name})), nil
}

func (p *layerProvider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	i, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	return &cluster.Description{Info: *i}, nil
}

// Grant grants on the host, for the host's twin of the ServiceAccount.
func (p *layerProvider) Grant(ctx context.Context, _ cluster.Ref, g cluster.Grant) error {
	g.ServiceAccount += "-twin"
	return p.host.Grant(ctx, p.hostRef, g)
}

type layerNames struct{ vc string }

func (n layerNames) HostObject(o cluster.Object) (cluster.Object, bool) {
	if o.Resource != "pods" {
		return cluster.Object{}, false
	}
	return cluster.Object{
		Resource:  "pods",
		Namespace: "vcluster-" + n.vc,
		Name:      o.Name + "-x-" + o.Namespace + "-x-" + n.vc,
	}, true
}

// probeOptions are the probe add-on's options.
type probeOptions struct {
	Prefix string `yaml:"prefix"`
}

// probeDriver is an add-on that records installs by cluster ID, reads the
// session it is given, and offers outputs.
type probeDriver struct{ st *probeState }

type probeState struct {
	installed map[string]bool
	mu        sync.Mutex
}

func (probeDriver) Name() string { return "probe" }
func (probeDriver) Options() any { return &probeOptions{} }

func (d probeDriver) Open(_ context.Context, o any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	opts, _ := o.(*probeOptions)
	prefix := "probe."
	if opts != nil && opts.Prefix != "" {
		prefix = opts.Prefix
	}
	return &probe{st: d.st, prefix: prefix}, nil
}

type probe struct {
	st     *probeState
	prefix string
}

func (*probe) Name() string { return "probe" }

// check reads everything the session offers, so a broken session fails
// the call.
func check(ctx context.Context, s cluster.Session) error {
	kc, err := s.Kubeconfig(ctx)
	if err != nil {
		return fmt.Errorf("kubeconfig: %w", err)
	}
	if !strings.Contains(string(kc), "server:") {
		return errors.New("the kubeconfig names no server")
	}
	if s.Capabilities().Layered {
		h, ok := s.Host()
		if !ok {
			return errors.New("a layered session has no host")
		}
		if _, err := h.Kubeconfig(ctx); err != nil {
			return fmt.Errorf("the host's kubeconfig: %w", err)
		}
		if _, ok := s.Names().HostObject(cluster.Object{Resource: "pods", Namespace: "web", Name: "api"}); !ok {
			return errors.New("a layered session maps no pod to the host")
		}
	}
	return nil
}

func (a *probe) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if s.Cluster().Name == "no-probes" {
		return nil, &cluster.UnsupportedError{Provider: s.Cluster().Provider, Op: "running the probe"}
	}
	if err := check(ctx, s); err != nil {
		return nil, err
	}
	cluster.Report(ctx, cluster.Event{Source: "probe", Op: cluster.OpInstall, Message: "probing " + s.Cluster().Name})
	a.st.mu.Lock()
	defer a.st.mu.Unlock()
	a.st.installed[s.Cluster().ID] = true
	return &addon.Status{
		Installed: true, Ready: true, Version: "v1",
		Endpoints: []addon.Endpoint{{Name: "web", Namespace: "probe", Service: "probe", Port: 8080}},
	}, nil
}

func (a *probe) Status(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := check(ctx, s); err != nil {
		return nil, err
	}
	a.st.mu.Lock()
	defer a.st.mu.Unlock()
	in := a.st.installed[s.Cluster().ID]
	return &addon.Status{Installed: in, Ready: in}, nil
}

func (a *probe) Uninstall(ctx context.Context, s cluster.Session) error {
	if err := check(ctx, s); err != nil {
		return err
	}
	a.st.mu.Lock()
	defer a.st.mu.Unlock()
	delete(a.st.installed, s.Cluster().ID)
	return nil
}

func (a *probe) Outputs(context.Context) (*addon.Outputs, error) {
	return &addon.Outputs{
		Prefix: a.prefix, Values: map[string]string{a.prefix + "host": "probe.probe.svc"},
		Services: map[string]addon.Service{"cache/web": {Outputs: map[string]string{"host": "probe"}}},
	}, nil
}
