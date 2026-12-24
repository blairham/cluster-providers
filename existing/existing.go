// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package existing is the provider for a cluster that already exists: one
// context of a kubeconfig the caller names. It never reads $KUBECONFIG or a
// default location, never changes the file it reads, and never changes its
// current context. Its sessions hand out a self-contained kubeconfig holding
// that one context alone, with any certificate files it named inlined.
//
// It creates nothing and owns nothing: Ensure returns a context that exists
// and a [*cluster.UnsupportedError] for one that does not, and Delete refuses
// every cluster with a [*cluster.NotOwnedError]. A [cluster.Ref]'s Name is the
// context; empty means [Options.Context], and when that is empty too, the
// file's current context.
package existing

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/blairham/stack-spec/engine"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kube"
	"github.com/blairham/cluster-providers/internal/session"
)

// Name returns the provider's registered name: "existing".
func Name() string { return "existing" }

// Options choose the kubeconfig.
type Options struct {
	// Kubeconfig is the absolute path of the kubeconfig file. Required.
	Kubeconfig string `yaml:"kubeconfig" long:"kubeconfig" value-name:"PATH" description:"kubeconfig file of the existing cluster"`
	// Context is the context used when a [cluster.Ref] names none. Empty
	// means the file's current context.
	Context string `yaml:"context" long:"context" value-name:"NAME" description:"kubeconfig context of the existing cluster"`
}

// Driver returns the driver that registers the provider.
func Driver() cluster.Driver { return driver{} }

type driver struct{}

func (driver) Name() string { return Name() }
func (driver) Options() any { return &Options{} }

func (driver) Open(_ context.Context, options any, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, ok := options.(*Options)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{fmt.Sprintf("options are %T, want *existing.Options", options)},
		}
	}
	return New(*o)
}

// New returns the provider for the kubeconfig o names. The path must be
// absolute: the library never resolves against the working directory.
func New(o Options) (cluster.Provider, error) {
	var problems []string
	switch {
	case o.Kubeconfig == "":
		problems = append(problems, "kubeconfig: no file was named")
	case !filepath.IsAbs(o.Kubeconfig):
		problems = append(problems, fmt.Sprintf("kubeconfig: %q is not an absolute path", o.Kubeconfig))
	}
	if problems != nil {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: problems}
	}
	return &provider{NoGrants: cluster.NoGrants{Provider: Name()}, path: o.Kubeconfig, context: o.Context}, nil
}

type provider struct {
	cluster.NoGrants
	path, context string
}

func (*provider) Name() string { return Name() }

// load reads the file and returns the context ref names and a flattened
// kubeconfig holding it alone, or a *cluster.NotFoundError.
func (p *provider) load(ref cluster.Ref) (string, []byte, error) {
	cfg, err := clientcmd.LoadFromFile(p.path)
	if err != nil {
		return "", nil, fmt.Errorf("existing: reading the kubeconfig: %w", err)
	}
	name := ref.Name
	if name == "" {
		name = p.context
	}
	if name == "" {
		name = cfg.CurrentContext
	}
	if _, ok := cfg.Contexts[name]; !ok || name == "" {
		return "", nil, &cluster.NotFoundError{Provider: Name(), Ref: cluster.Ref{Name: name}}
	}
	cfg.CurrentContext = name
	if err = clientcmdapi.MinifyConfig(cfg); err != nil {
		return "", nil, fmt.Errorf("existing: context %q: %w", name, err)
	}
	if err = clientcmdapi.FlattenConfig(cfg); err != nil {
		return "", nil, fmt.Errorf("existing: context %q: %w", name, err)
	}
	cfg.Extensions = nil
	kc, err := clientcmd.Write(*cfg)
	if err != nil {
		return "", nil, fmt.Errorf("existing: context %q: %w", name, err)
	}
	return name, kc, nil
}

// connect reads the context and the cluster behind it.
func (p *provider) connect(ctx context.Context, ref cluster.Ref) (*cluster.Info, []byte, error) {
	name, kc, err := p.load(ref)
	if err != nil {
		return nil, nil, err
	}
	c, _, err := kube.Client(kc, Name())
	if err != nil {
		return nil, nil, err
	}
	id, err := kube.ID(ctx, c)
	if err != nil {
		return nil, nil, fmt.Errorf("existing: context %q: %w", name, err)
	}
	caps, err := kube.Discover(ctx, c)
	if err != nil {
		return nil, nil, fmt.Errorf("existing: context %q: %w", name, err)
	}
	return &cluster.Info{
		Ref: cluster.Ref{Name: name}, Provider: Name(), ID: id, Capabilities: caps,
	}, kc, nil
}

// Lookup reads the context and the cluster's ID and capabilities. It
// changes nothing.
func (p *provider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	info, _, err := p.connect(ctx, ref)
	return info, err
}

// Ensure returns the cluster when its context exists; it cannot create one.
func (p *provider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	info, err := p.Lookup(ctx, req.Ref)
	if errors.Is(err, cluster.ErrNotFound) {
		return nil, &cluster.UnsupportedError{Provider: Name(), Op: "creating a cluster"}
	}
	return info, err
}

// Delete refuses every cluster: none was created by this provider. A
// missing context is not an error.
func (p *provider) Delete(_ context.Context, ref cluster.Ref) error {
	name, _, err := p.load(ref)
	if errors.Is(err, cluster.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return &cluster.NotOwnedError{Provider: Name(), Ref: cluster.Ref{Name: name}}
}

// Open connects to the context.
func (p *provider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	info, kc, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	cl := engine.Cluster{Provider: Name(), Name: info.Ref.Name, ID: info.ID}
	return session.New(cl, kc, info.Capabilities), nil
}

// Describe adds the server, version and nodes to Lookup's answer.
func (p *provider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	info, kc, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	c, cfg, err := kube.Client(kc, Name())
	if err != nil {
		return nil, err
	}
	d := &cluster.Description{Info: *info}
	if err := kube.Describe(ctx, c, cfg, d); err != nil {
		return nil, fmt.Errorf("existing: context %q: %w", info.Ref.Name, err)
	}
	d.Details = []cluster.Detail{{Name: "kubeconfig", Value: p.path}}
	return d, nil
}
