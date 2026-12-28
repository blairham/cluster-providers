// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package docker is the provider for a Docker daemon: its sessions are
// stack-spec docker sessions ([engine.SessionDocker]), for an engine that
// runs containers through the Docker API rather than on Kubernetes. It is a
// [cluster.KindedDriver].
//
// It attaches and owns nothing. The one cluster is the daemon, named
// [Options.Name] ("default" unless set); any other name is not found.
// Ensure returns the daemon, never creating one, and a
// [*cluster.UnsupportedError] for any other name; Delete refuses the daemon
// with a [*cluster.NotOwnedError]. Every read pings the daemon, so an
// unreachable one is an error, not a missing cluster.
//
// The endpoint is, in order, the first of:
//
//  1. [Options.Host];
//  2. DOCKER_HOST from [cluster.Settings] Env (never the process's own
//     environment), with TLS material from DOCKER_TLS_VERIFY and
//     DOCKER_CERT_PATH;
//  3. the Docker context DOCKER_CONTEXT names;
//  4. the Docker context currentContext names in $DOCKER_CONFIG/config.json
//     ($HOME/.docker/config.json when DOCKER_CONFIG is unset; both from
//     Settings.Env);
//  5. the local socket unix:///var/run/docker.sock ([DefaultHost]).
//
// A context resolves through Docker's context store under DOCKER_CONFIG:
// the docker endpoint's Host in contexts/meta/<sha256 of the name>/meta.json,
// and ca.pem, cert.pem and key.pem in contexts/tls/<sha256 of the
// name>/docker when they are there. The context "default" means the local
// socket. A named context that does not exist is an error naming it, never a
// fallback, and so is one that skips TLS verification. Docker's config and
// context store are only read, never written.
//
// TLS material is [Options.TLS], else a context's, else, when Settings.Env
// sets DOCKER_TLS_VERIFY, ca.pem, cert.pem and key.pem in DOCKER_CERT_PATH,
// which must then be set too. unix and tcp endpoints are supported; ssh and
// npipe are refused. TLS is always verified, and an endpoint on another
// machine without TLS is refused, since its traffic, the containers' secrets
// included, would cross the network in the clear.
package docker

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/dockerapi"
)

// Name returns the provider's registered name: "docker".
func Name() string { return "docker" }

// DefaultHost is the endpoint used when neither the options, DOCKER_HOST
// nor a Docker context name one.
func DefaultHost() string { return "unix:///var/run/docker.sock" }

// DefaultName is the daemon's cluster name when [Options.Name] is empty.
func DefaultName() string { return "default" }

// Options choose the daemon.
type Options struct {
	// Host is the Docker API endpoint, as DOCKER_HOST spells it:
	// unix:///path or tcp://host:port. Empty means DOCKER_HOST from the
	// settings' Env, then the Docker context (DOCKER_CONTEXT, then
	// currentContext in Docker's config), then [DefaultHost].
	Host string `yaml:"host" long:"host" value-name:"URL" description:"Docker API endpoint (unix:// or tcp://)"`
	// Name is the daemon's cluster name. Empty means [DefaultName].
	Name string `yaml:"name" long:"name" value-name:"NAME" description:"cluster name the daemon answers to"`
	// TLS names the PEM files for a tcp endpoint. Empty means the
	// DOCKER_TLS_VERIFY and DOCKER_CERT_PATH of the settings' Env, if set.
	TLS TLS `yaml:"tls"`
}

// TLS names a TLS endpoint's PEM files, by absolute path.
type TLS struct {
	// CA verifies the daemon; empty means the system roots.
	CA string `yaml:"ca"`
	// Cert and Key are the client's certificate and key: both or neither.
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

func (t TLS) empty() bool { return t == TLS{} }

// Driver returns the driver that registers the provider.
func Driver() cluster.Driver { return driver{} }

type driver struct{}

func (driver) Name() string                    { return Name() }
func (driver) Options() any                    { return &Options{} }
func (driver) SessionKind() engine.SessionKind { return engine.SessionDocker }

func (driver) Open(_ context.Context, options any, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, ok := options.(*Options)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{fmt.Sprintf("options are %T, want *docker.Options", options)},
		}
	}
	return New(*o, s.Env)
}

// New returns the provider for the daemon o names, reading DOCKER_HOST,
// DOCKER_TLS_VERIFY, DOCKER_CERT_PATH, DOCKER_CONTEXT, DOCKER_CONFIG and
// HOME from env (the settings' Env) for what o leaves out. It reads Docker's
// config, its context store and the TLS files once, here.
func New(o Options, env []string) (cluster.Provider, error) {
	vars := lookup(env)
	if o.Host == "" {
		o.Host = vars["DOCKER_HOST"]
	}
	var problems []string
	var ctx *dockerContext
	if o.Host == "" {
		ctx, problems = fromContext(vars)
		if ctx != nil {
			o.Host = ctx.host
		}
	}
	if o.Host == "" {
		o.Host = DefaultHost()
	}
	if o.Name == "" {
		o.Name = DefaultName()
	}
	tlsFiles := o.TLS
	if tlsFiles.empty() && ctx != nil {
		tlsFiles = ctx.tls
	} else if tlsFiles.empty() && vars["DOCKER_TLS_VERIFY"] != "" {
		dir := vars["DOCKER_CERT_PATH"]
		switch {
		case dir == "":
			problems = append(problems, "DOCKER_TLS_VERIFY is set but DOCKER_CERT_PATH is not")
		case !filepath.IsAbs(dir):
			problems = append(problems, fmt.Sprintf("DOCKER_CERT_PATH %q is not an absolute path", dir))
		default:
			tlsFiles = TLS{
				CA: filepath.Join(dir, "ca.pem"), Cert: filepath.Join(dir, "cert.pem"), Key: filepath.Join(dir, "key.pem"),
			}
		}
	}
	ep := engine.DockerEndpoint{Host: o.Host}
	if !tlsFiles.empty() {
		t, tproblems := readTLS(tlsFiles)
		problems = append(problems, tproblems...)
		ep.TLS = t
	}
	problems = append(problems, checkEndpoint(ep)...)
	if problems != nil {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: problems}
	}
	return &provider{NoGrants: cluster.NoGrants{Provider: Name()}, ep: ep, name: o.Name}, nil
}

// lookup maps "KEY=value" entries; a later entry wins, as in a process.
func lookup(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok {
			m[k] = v
		}
	}
	return m
}

func readTLS(f TLS) (*engine.DockerTLS, []string) {
	var problems []string
	read := func(what, path string) []byte {
		if path == "" {
			return nil
		}
		if !filepath.IsAbs(path) {
			problems = append(problems, fmt.Sprintf("tls.%s: %q is not an absolute path", what, path))
			return nil
		}
		b, err := os.ReadFile(path) //nolint:gosec // the caller names its own TLS files
		if err != nil {
			problems = append(problems, fmt.Sprintf("tls.%s: %v", what, err))
		}
		return b
	}
	t := &engine.DockerTLS{CA: read("ca", f.CA), Cert: read("cert", f.Cert), Key: read("key", f.Key)}
	if (f.Cert == "") != (f.Key == "") {
		problems = append(problems, "tls: a client certificate needs both cert and key")
	}
	return t, problems
}

// checkEndpoint refuses what this provider does not speak, and a plain
// connection to another machine.
func checkEndpoint(ep engine.DockerEndpoint) []string {
	c, err := dockerapi.New(ep)
	if err != nil {
		return []string{fmt.Sprintf("host %q: %v", ep.Host, err)}
	}
	c.Close()
	u, err := url.Parse(ep.Host)
	if err != nil || u.Scheme != "tcp" || ep.TLS != nil {
		return nil
	}
	if !loopback(u.Hostname()) {
		return []string{fmt.Sprintf(
			"host %q: a tcp endpoint on another machine needs tls; without it the Docker API is unencrypted", ep.Host,
		)}
	}
	return nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type provider struct {
	cluster.NoGrants
	ep   engine.DockerEndpoint
	name string
}

func (*provider) Name() string { return Name() }

// daemon is what one connection to the daemon read.
type daemon struct {
	info    *dockerapi.Info
	version *dockerapi.Version
}

// connect pings the daemon ref names and reads its identity, or returns a
// *cluster.NotFoundError for any other name.
func (p *provider) connect(ctx context.Context, ref cluster.Ref, withVersion bool) (*cluster.Info, *daemon, error) {
	name := ref.Name
	if name == "" {
		name = p.name
	}
	if name != p.name {
		return nil, nil, &cluster.NotFoundError{Provider: Name(), Ref: cluster.Ref{Name: name}}
	}
	c, err := dockerapi.New(p.ep)
	if err != nil {
		return nil, nil, err
	}
	defer c.Close()
	if err = c.Ping(ctx); err != nil {
		return nil, nil, fmt.Errorf("docker: the daemon at %s: %w", p.ep.Host, err)
	}
	d := &daemon{}
	if d.info, err = c.Info(ctx); err != nil {
		return nil, nil, fmt.Errorf("docker: the daemon at %s: %w", p.ep.Host, err)
	}
	if d.info.ID == "" {
		return nil, nil, fmt.Errorf("docker: the daemon at %s reports no ID", p.ep.Host)
	}
	if withVersion {
		if d.version, err = c.Version(ctx); err != nil {
			return nil, nil, fmt.Errorf("docker: the daemon at %s: %w", p.ep.Host, err)
		}
	}
	return &cluster.Info{Ref: cluster.Ref{Name: name}, Provider: Name(), ID: d.info.ID}, d, nil
}

// Lookup reads the daemon's ID. It changes nothing.
func (p *provider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	info, _, err := p.connect(ctx, ref, false)
	return info, err
}

// Ensure returns the daemon; it cannot create one.
func (p *provider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	info, err := p.Lookup(ctx, req.Ref)
	if errors.Is(err, cluster.ErrNotFound) {
		return nil, &cluster.UnsupportedError{Provider: Name(), Op: "creating a daemon"}
	}
	return info, err
}

// Delete refuses the daemon, which this provider did not create; any
// other name is not there to delete.
func (p *provider) Delete(_ context.Context, ref cluster.Ref) error {
	name := ref.Name
	if name == "" {
		name = p.name
	}
	if name != p.name {
		return nil
	}
	return &cluster.NotOwnedError{Provider: Name(), Ref: cluster.Ref{Name: name}}
}

// Open returns a docker session to the daemon.
func (p *provider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	info, _, err := p.connect(ctx, ref, false)
	if err != nil {
		return nil, err
	}
	return &session{cl: engine.Cluster{Provider: Name(), Name: info.Ref.Name, ID: info.ID}, ep: p.ep}, nil
}

// Describe adds the endpoint, the engine's version and the daemon as the
// one node.
func (p *provider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	info, d, err := p.connect(ctx, ref, true)
	if err != nil {
		return nil, err
	}
	node := d.info.Name
	if node == "" {
		node = info.Ref.Name
	}
	return &cluster.Description{
		Info:    *info,
		Server:  p.ep.Host,
		Version: d.version.Version,
		Nodes:   []cluster.Node{{Name: node}},
		Details: []cluster.Detail{
			{Name: "api version", Value: d.version.APIVersion},
			{Name: "platform", Value: d.version.Os + "/" + d.version.Arch},
			{Name: "tls", Value: fmt.Sprint(p.ep.TLS != nil)},
		},
	}, nil
}

// session is a docker session: an engine.DockerSession.
type session struct {
	ep engine.DockerEndpoint
	cl engine.Cluster
}

func (s *session) Cluster() engine.Cluster          { return s.cl }
func (*session) Kind() engine.SessionKind           { return engine.SessionDocker }
func (*session) Capabilities() cluster.Capabilities { return cluster.Capabilities{} }
func (*session) Host() (cluster.Session, bool)      { return nil, false }
func (*session) Names() cluster.NameMap             { return nil }
func (*session) Close() error                       { return nil }

// Kubeconfig returns engine.ErrNotKubernetes: a daemon is not a cluster.
func (*session) Kubeconfig(context.Context) ([]byte, error) { return nil, engine.ErrNotKubernetes }

// Docker returns the endpoint, its TLS material copied, so a caller cannot
// change the session's.
func (s *session) Docker(context.Context) (engine.DockerEndpoint, error) {
	ep := engine.DockerEndpoint{Host: s.ep.Host}
	if s.ep.TLS != nil {
		ep.TLS = &engine.DockerTLS{
			CA: clone(s.ep.TLS.CA), Cert: clone(s.ep.TLS.Cert), Key: clone(s.ep.TLS.Key),
		}
	}
	return ep, nil
}

func clone(b []byte) []byte {
	if b == nil {
		return nil
	}
	return append([]byte(nil), b...)
}
