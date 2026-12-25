// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package k3s is the provider for k3s clusters: one k3s server in one docker
// container, made through the docker Engine API with explicit options. The
// docker endpoint is named ([Options.DockerHost]), never read from the
// environment or the docker CLI's configuration, and a cluster's kubeconfig
// is never merged into the caller's.
//
// Each cluster gets a bridge network of its own and the container a fixed
// address on it: on a shared network a restarted k3s server can come back
// with another address and then exits. Docker picks the API server's host
// port when the container starts, and the provider reads it back, so two
// clusters started at once never race for one. The kubeconfig names the API
// server at the docker endpoint's host: 127.0.0.1 for a local socket, the
// endpoint's host for a remote daemon, which is also in the server's
// certificate.
//
// Ownership is a record under [cluster.Settings.StateDir], written before
// anything is created, so a creation that fails halfway still leaves a
// cluster [cluster.Provider.Delete] can remove. Everything a cluster is made
// of carries its name's label, which is how Delete finds it. A k3s cluster
// with no record from this caller is never deleted, and is adopted only when
// asked.
package k3s

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kube"
	"github.com/blairham/cluster-providers/internal/session"
)

// Name returns the provider's registered name: "k3s".
func Name() string { return "k3s" }

// Image is the pinned k3s server image, by tag and digest.
const Image = "rancher/k3s:v1.37.4-k3s1@sha256:df13d70f3ae9f8b4fc60516ef6c78d6f7da7367e41016611ed9a7f2e9b804f9a"

// Options configure the clusters the provider makes.
type Options struct {
	// Image is the k3s server image; empty means [Image].
	Image string `yaml:"image" long:"image" value-name:"IMAGE" description:"k3s server image"`
	// DockerHost is the docker endpoint: unix:///path for a local socket,
	// or tcp://host:port for a remote daemon. Empty means the local default
	// socket. ssh:// is not supported: it needs the docker CLI.
	DockerHost string `yaml:"dockerHost" long:"docker-host" value-name:"URL" description:"docker endpoint (unix:// or tcp://)"`
	// TLSDir holds ca.pem, cert.pem and key.pem for a tcp:// endpoint that
	// requires TLS. Empty means plain TCP.
	TLSDir string `yaml:"tlsDir" long:"docker-tls-dir" value-name:"DIR" description:"directory with the docker endpoint's ca.pem, cert.pem and key.pem"`
	// Disable lists k3s's packaged components to leave out, as its
	// --disable flag takes them (traefik, servicelb, metrics-server,
	// local-storage, coredns).
	Disable []string `yaml:"disable" long:"disable" value-name:"NAME" description:"a packaged k3s component to leave out"`
}

// readyTimeout bounds how long Ensure waits for the API server and a ready
// node.
const readyTimeout = 5 * time.Minute

// Driver returns the driver that registers the provider.
func Driver() cluster.Driver { return driver{} }

type driver struct{}

func (driver) Name() string { return Name() }
func (driver) Options() any { return &Options{} }

func (driver) Open(_ context.Context, options any, s cluster.Settings) (cluster.Provider, error) {
	o, ok := options.(*Options)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{fmt.Sprintf("options are %T, want *k3s.Options", options)},
		}
	}
	return New(*o, s)
}

// New returns the provider. Settings need an owner and a StateDir, which
// must be an absolute path.
func New(o Options, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	ep, problems := parseEndpoint(o.DockerHost)
	if o.TLSDir != "" {
		if ep.local {
			problems = append(problems, "docker TLS directory: TLS applies only to a tcp:// endpoint")
		} else if !filepath.IsAbs(o.TLSDir) {
			problems = append(problems, fmt.Sprintf("docker TLS directory %q is not an absolute path", o.TLSDir))
		}
	}
	for _, d := range o.Disable {
		if d == "" || strings.ContainsAny(d, " ,=") {
			problems = append(problems, fmt.Sprintf("disable: %q is not a component name", d))
		}
	}
	switch {
	case s.StateDir == "":
		problems = append(problems, "the k3s provider needs a state directory for ownership records")
	case !filepath.IsAbs(s.StateDir):
		problems = append(problems, fmt.Sprintf("state directory %q is not an absolute path", s.StateDir))
	}
	if problems != nil {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: problems}
	}
	b, err := newEngine(ep, o.TLSDir)
	if err != nil {
		return nil, err
	}
	return newProvider(o, s, ep, b), nil
}

// endpoint is a docker endpoint and the address its published ports are
// reached at.
type endpoint struct {
	host string
	// apiHost is where a published port is reached from this machine.
	apiHost string
	// local is a socket on this machine, whose ports are published on
	// loopback only.
	local bool
}

// parseEndpoint checks a docker endpoint and finds the address its published
// ports are reached at.
func parseEndpoint(host string) (endpoint, []string) {
	if host == "" {
		return endpoint{host: defaultDockerHost, apiHost: loopback, local: true}, nil
	}
	u, err := url.Parse(host)
	if err != nil {
		return endpoint{}, []string{fmt.Sprintf("docker host %q: %v", host, err)}
	}
	switch u.Scheme {
	case "unix", "npipe":
		return endpoint{host: host, apiHost: loopback, local: true}, nil
	case "tcp":
		if u.Hostname() == "" || u.Port() == "" {
			return endpoint{}, []string{fmt.Sprintf("docker host %q: want tcp://host:port", host)}
		}
		return endpoint{host: host, apiHost: u.Hostname()}, nil
	default:
		return endpoint{}, []string{fmt.Sprintf("docker host %q: want unix:// or tcp://", host)}
	}
}

func newProvider(o Options, s cluster.Settings, ep endpoint, b backend) *provider {
	return &provider{NoGrants: cluster.NoGrants{Provider: Name()}, opts: o, settings: s, ep: ep, b: b}
}

type provider struct {
	b backend
	cluster.NoGrants
	ep       endpoint
	settings cluster.Settings
	opts     Options
}

func (*provider) Name() string { return Name() }

// dir is where the cluster's record lives.
func (p *provider) dir(name string) string { return filepath.Join(p.settings.StateDir, "k3s", name) }

func (p *provider) ownerFile(name string) string { return filepath.Join(p.dir(name), "owner") }

// owner reads the cluster's ownership record; empty when there is none.
func (p *provider) owner(name string) (string, error) {
	b, err := os.ReadFile(p.ownerFile(name))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("k3s: reading the ownership record of %q: %w", name, err)
	}
	return strings.TrimSpace(string(b)), nil
}

func (p *provider) mark(name string) error {
	if err := os.MkdirAll(p.dir(name), 0o700); err != nil {
		return fmt.Errorf("k3s: recording ownership of %q: %w", name, err)
	}
	if err := os.WriteFile(p.ownerFile(name), []byte(p.settings.Owner+"\n"), 0o600); err != nil {
		return fmt.Errorf("k3s: recording ownership of %q: %w", name, err)
	}
	return nil
}

func (p *provider) forget(name string) error {
	if err := os.RemoveAll(p.dir(name)); err != nil {
		return fmt.Errorf("k3s: removing the record of %q: %w", name, err)
	}
	return nil
}

// checkName refuses a name docker would refuse for a container or network,
// or that would leave the state directory.
func checkName(ref cluster.Ref) error {
	n := ref.Name
	ok := n != "" && len(n) <= 63
	for i, r := range n {
		lower := r >= 'a' && r <= 'z'
		digit := r >= '0' && r <= '9'
		if !lower && !digit && (r != '-' || i == 0) {
			ok = false
		}
	}
	if !ok {
		return &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{
				fmt.Sprintf("%q is not a k3s cluster name: want lowercase letters, digits and '-', not first", n),
			},
		}
	}
	return nil
}

// find reports the cluster's container, and whether it has one.
func (p *provider) find(ctx context.Context, name string) (*node, bool, error) {
	n, err := p.b.Find(ctx, name)
	switch {
	case errors.Is(err, errNoContainer):
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("k3s: finding %q: %w", name, err)
	}
	return n, true, nil
}

// connect reads a running cluster.
func (p *provider) connect(ctx context.Context, ref cluster.Ref) (*cluster.Info, []byte, error) {
	if err := checkName(ref); err != nil {
		return nil, nil, err
	}
	n, found, err := p.find(ctx, ref.Name)
	if err != nil {
		return nil, nil, err
	}
	if !found || !n.Running {
		return nil, nil, &cluster.NotFoundError{Provider: Name(), Ref: ref}
	}
	owner, err := p.owner(ref.Name)
	if err != nil {
		return nil, nil, err
	}
	kc, err := p.kubeconfig(ctx, ref.Name, n)
	if err != nil {
		return nil, nil, err
	}
	c, _, err := kube.Client(kc, Name())
	if err != nil {
		return nil, nil, err
	}
	id, err := kube.ID(ctx, c)
	if err != nil {
		return nil, nil, fmt.Errorf("k3s: cluster %q: %w", ref.Name, err)
	}
	caps, err := kube.Discover(ctx, c)
	if err != nil {
		return nil, nil, fmt.Errorf("k3s: cluster %q: %w", ref.Name, err)
	}
	if !p.disabled("servicelb") {
		// ServiceLB gives every LoadBalancer Service the node's address.
		caps.LoadBalancer = cluster.LoadBalancerProvided
	}
	return &cluster.Info{Ref: ref, Provider: Name(), ID: id, Owner: owner, Capabilities: caps}, kc, nil
}

func (p *provider) disabled(component string) bool { return slices.Contains(p.opts.Disable, component) }

// kubeconfig is the cluster's kubeconfig, naming the API server where this
// machine reaches it.
func (p *provider) kubeconfig(ctx context.Context, name string, n *node) ([]byte, error) {
	raw, err := p.b.Kubeconfig(ctx, n.ID)
	if err != nil {
		return nil, fmt.Errorf("k3s: the kubeconfig of %q: %w", name, err)
	}
	kc, err := rewriteKubeconfig(raw, name, p.ep.apiHost, n.APIPort)
	if err != nil {
		return nil, fmt.Errorf("k3s: the kubeconfig of %q: %w", name, err)
	}
	return kc, nil
}

// Lookup reports a running k3s cluster. It changes nothing.
func (p *provider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	info, _, err := p.connect(ctx, ref)
	return info, err
}

// Ensure creates the cluster, or returns it when this caller owns it. A
// cluster with no record from this caller is refused unless req.Adopt.
func (p *provider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	if err := checkName(req.Ref); err != nil {
		return nil, err
	}
	name := req.Ref.Name
	_, found, err := p.find(ctx, name)
	if err != nil {
		return nil, err
	}
	if found {
		return p.claim(ctx, req)
	}

	// The record comes first, so a half-made cluster is still ours.
	if merr := p.mark(name); merr != nil {
		return nil, merr
	}
	if _, err = p.b.Create(ctx, p.spec(name)); err != nil {
		return nil, fmt.Errorf("k3s: creating %q: %w", name, err)
	}
	if werr := p.waitReady(ctx, req.Ref); werr != nil {
		return nil, werr
	}
	info, err := p.Lookup(ctx, req.Ref)
	if err != nil {
		return nil, err
	}
	info.Created = true
	return info, nil
}

// claim returns a cluster this caller owns, or adopts one it does not when
// req.Adopt.
func (p *provider) claim(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	owner, err := p.owner(req.Ref.Name)
	if err != nil {
		return nil, err
	}
	if owner != p.settings.Owner {
		if !req.Adopt {
			return nil, &cluster.NotOwnedError{Provider: Name(), Ref: req.Ref, Owner: owner}
		}
		if err := p.mark(req.Ref.Name); err != nil {
			return nil, err
		}
	}
	if err := p.waitReady(ctx, req.Ref); err != nil {
		return nil, err
	}
	return p.Lookup(ctx, req.Ref)
}

// spec is the cluster to create.
func (p *provider) spec(name string) createSpec {
	image := p.opts.Image
	if image == "" {
		image = Image
	}
	args := make([]string, 0, 3+len(p.opts.Disable))
	args = append(args, "server", "--tls-san="+p.ep.apiHost, "--tls-san="+loopback)
	for _, d := range p.opts.Disable {
		args = append(args, "--disable="+d)
	}
	bind := loopback
	if !p.ep.local {
		// A remote daemon's loopback is not reachable from here.
		bind = anyAddress
	}
	return createSpec{Name: name, Image: image, Args: args, Bind: bind, Owner: p.settings.Owner}
}

// waitReady waits until the API server answers and a node is ready.
func (p *provider) waitReady(ctx context.Context, ref cluster.Ref) error {
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	var last error
	for {
		last = p.ready(ctx, ref)
		if last == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("k3s: %q is not ready: %w", ref.Name, errors.Join(ctx.Err(), last))
		case <-time.After(pollInterval):
		}
	}
}

// pollInterval is how often waitReady asks.
const pollInterval = time.Second

func (p *provider) ready(ctx context.Context, ref cluster.Ref) error {
	n, found, err := p.find(ctx, ref.Name)
	if err != nil {
		return err
	}
	if !found || !n.Running {
		return errors.New("its container is not running")
	}
	kc, err := p.kubeconfig(ctx, ref.Name, n)
	if err != nil {
		return err
	}
	c, _, err := kube.Client(kc, Name())
	if err != nil {
		return err
	}
	return nodeReady(ctx, c)
}

// Delete removes the cluster when this caller's record is on it, and the
// record with it. A missing cluster is not an error, and its leftover
// record is removed.
func (p *provider) Delete(ctx context.Context, ref cluster.Ref) error {
	if err := checkName(ref); err != nil {
		return err
	}
	owner, err := p.owner(ref.Name)
	if err != nil {
		return err
	}
	_, found, err := p.find(ctx, ref.Name)
	if err != nil {
		return err
	}
	if owner != p.settings.Owner {
		if !found {
			return nil
		}
		return &cluster.NotOwnedError{Provider: Name(), Ref: ref, Owner: owner}
	}
	// A half-made cluster may have a network and no container, so remove by
	// label even when Find saw nothing.
	if err := p.b.Remove(ctx, ref.Name); err != nil {
		return fmt.Errorf("k3s: deleting %q: %w", ref.Name, err)
	}
	return p.forget(ref.Name)
}

// Open connects to a running cluster.
func (p *provider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	info, kc, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	return session.New(engine.Cluster{Provider: Name(), Name: ref.Name, ID: info.ID}, kc, info.Capabilities), nil
}

// Describe adds the server, version, nodes, container and docker endpoint.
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
		return nil, fmt.Errorf("k3s: cluster %q: %w", ref.Name, err)
	}
	d.Details = []cluster.Detail{
		{Name: "container", Value: containerName(ref.Name)},
		{Name: "docker", Value: p.ep.host},
	}
	return d, nil
}
