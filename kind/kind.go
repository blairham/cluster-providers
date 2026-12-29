// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kind is the provider for local clusters made with kind, through
// the kind Go library with explicit options: the container runtime is named,
// never detected from the environment, and a cluster's kubeconfig is written
// only under [cluster.Settings.StateDir], never merged into the caller's.
//
// Ownership is a record under StateDir, written before a cluster is created,
// so a creation that fails halfway still leaves a cluster
// [cluster.Provider.Delete] can remove. Nodes carry no owner label: a kubelet
// may not give its own node labels under kubernetes.io, and kind applies node
// labels through the kubelet. A kind
// cluster with no record from this caller is never deleted, and is adopted
// only when asked.
//
// With [Options.Registry], a cluster the provider creates gets a local image
// registry: a container of its own beside the nodes, labeled with the
// cluster and the owner ([LabelCluster], [LabelOwner]), which is its
// ownership, since kind does not know it. Delete removes it only when both
// labels match; a container it did not make is never touched. Every node's
// containerd resolves localhost:<port> to it, and the KEP-1755 ConfigMap
// kube-public/local-registry-hosting names it, which is also where
// [cluster.Capabilities.Registry] is read from. Ensure on a cluster that
// exists reuses the registry this caller made for it, and refuses one
// without it with a [*RegistryError] rather than retrofit a cluster whose
// nodes were not made for it.
//
// Two departures from this module's rules, both forced by the kind library
// and confined to this package:
//
//   - The kind library uses the environment of the program that embeds
//     this package. Its container-runtime commands inherit it (they run
//     through a package-level command runner with no environment setting,
//     and replacing that runner would change it for every user of the
//     library in the program), and it reads a few variables itself: its
//     KIND_EXPERIMENTAL_*_NETWORK overrides and the proxy variables it
//     passes to nodes. [cluster.Settings.Env] is therefore not applied;
//     this is how DOCKER_HOST and the like reach the runtime. Kubeconfig
//     paths are always given explicitly, so the library never reads
//     $KUBECONFIG or the home directory.
//   - Creating a cluster cannot be interrupted midway, because the kind
//     library's create takes no context. A canceled context makes Ensure
//     return at once with the context's error; the cluster it was making is
//     already marked as owned, so Delete removes it.
package kind

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kube"
	"github.com/blairham/cluster-providers/internal/session"
)

// Name returns the provider's registered name: "kind".
func Name() string { return "kind" }

// The container runtimes.
const (
	RuntimeDocker = "docker"
	RuntimePodman = "podman"
)

// Options configure the clusters the provider makes.
type Options struct {
	// NodeImage is the node image; empty means the kind library's pinned
	// default.
	NodeImage string `yaml:"nodeImage" long:"node-image" value-name:"IMAGE" description:"kind node image"`
	// Runtime is the container runtime: "docker" (the default) or
	// "podman".
	Runtime string `yaml:"runtime" long:"runtime" value-name:"NAME" description:"container runtime: docker or podman"`
	// Workers is how many worker nodes beside the control plane.
	Workers int `yaml:"workers" long:"workers" value-name:"N" description:"worker nodes beside the control plane"`
	// Mounts are host directories every node mounts, for workloads that
	// mount a host path. They are fixed when the cluster is made: an
	// existing cluster keeps the mounts it was made with.
	Mounts []Mount `yaml:"mounts"`
	// Ports publish ports of the control-plane node on this machine, so a
	// NodePort Service (or a hostPort) is reached at a fixed local port.
	// Like Mounts, they are fixed when the cluster is made: an existing
	// cluster keeps the ports it was made with.
	Ports []Port `yaml:"ports"`
	// Registry runs a local image registry beside a cluster this provider
	// creates: a registry:2 container named <cluster>-registry, published
	// on a free port of 127.0.0.1 and on the kind network, with every
	// node's containerd resolving localhost:<port> to it and the KEP-1755
	// ConfigMap kube-public/local-registry-hosting naming it. The cluster's
	// Capabilities report it as its Registry, and Delete removes it with
	// the cluster. A cluster that exists without one is refused rather than
	// changed (see [RegistryError]).
	Registry bool `yaml:"registry" long:"registry" description:"run a local image registry beside a created cluster"`
}

// Mount is a host directory a node mounts.
type Mount struct {
	// HostPath is the directory on this machine; it must be absolute.
	HostPath string `yaml:"hostPath"`
	// ContainerPath is where the node mounts it; empty means HostPath, so
	// a host path means the same on the node.
	ContainerPath string `yaml:"containerPath"`
	ReadOnly      bool   `yaml:"readOnly"`
}

// The protocols a [Port] may publish.
const (
	ProtocolTCP = "TCP"
	ProtocolUDP = "UDP"
)

// Port is a port of the control-plane node published on this machine.
type Port struct {
	// ListenAddress is the local address it is published on; empty means
	// 127.0.0.1, so nothing is reachable from other machines unless asked.
	ListenAddress string `yaml:"listenAddress"`
	// Protocol is "TCP" (the default) or "UDP".
	Protocol string `yaml:"protocol"`
	// HostPort is the port on this machine, 1 to 65535.
	HostPort int `yaml:"hostPort"`
	// ContainerPort is the node's port, 1 to 65535: a NodePort Service's
	// node port, or a pod's hostPort.
	ContainerPort int `yaml:"containerPort"`
}

// localhost is where a [Port] is published by default.
const localhost = "127.0.0.1"

// readyTimeout bounds how long create waits for the control plane.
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
			Problems: []string{fmt.Sprintf("options are %T, want *kind.Options", options)},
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
	var problems []string
	switch o.Runtime {
	case "", RuntimeDocker, RuntimePodman:
	default:
		problems = append(problems, fmt.Sprintf("runtime: %q is not docker or podman", o.Runtime))
	}
	if o.Workers < 0 {
		problems = append(problems, fmt.Sprintf("workers: %d is negative", o.Workers))
	}
	for i, m := range o.Mounts {
		if !filepath.IsAbs(m.HostPath) {
			problems = append(problems, fmt.Sprintf("mounts[%d].hostPath: %q is not an absolute path", i, m.HostPath))
		}
		if m.ContainerPath != "" && !filepath.IsAbs(m.ContainerPath) {
			problems = append(problems, fmt.Sprintf("mounts[%d].containerPath: %q is not an absolute path", i, m.ContainerPath))
		}
	}
	problems = append(problems, portProblems(o.Ports)...)
	switch {
	case s.StateDir == "":
		problems = append(problems, "the kind provider needs a state directory for ownership records and kubeconfigs")
	case !filepath.IsAbs(s.StateDir):
		problems = append(problems, fmt.Sprintf("state directory %q is not an absolute path", s.StateDir))
	}
	if problems != nil {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: problems}
	}
	return newProvider(o, s, libraryBackend(o.Runtime), cliContainers(o.Runtime)), nil
}

// portProblems checks the ports: in range, a known protocol, a valid
// listen address, and no local address, port and protocol published twice.
func portProblems(ports []Port) []string {
	var problems []string
	seen := map[string]int{}
	for i, p := range ports {
		if p.HostPort < 1 || p.HostPort > 65535 {
			problems = append(problems, fmt.Sprintf("ports[%d].hostPort: %d is not between 1 and 65535", i, p.HostPort))
		}
		if p.ContainerPort < 1 || p.ContainerPort > 65535 {
			problems = append(
				problems,
				fmt.Sprintf("ports[%d].containerPort: %d is not between 1 and 65535", i, p.ContainerPort),
			)
		}
		proto := strings.ToUpper(p.Protocol)
		switch proto {
		case "":
			proto = ProtocolTCP
		case ProtocolTCP, ProtocolUDP:
		default:
			problems = append(problems, fmt.Sprintf("ports[%d].protocol: %q is not TCP or UDP", i, p.Protocol))
		}
		addr := p.ListenAddress
		if addr == "" {
			addr = localhost
		} else if net.ParseIP(addr) == nil {
			problems = append(problems, fmt.Sprintf("ports[%d].listenAddress: %q is not an IP address", i, addr))
		}
		key := net.JoinHostPort(addr, strconv.Itoa(p.HostPort)) + "/" + proto
		if j, dup := seen[key]; dup {
			problems = append(problems, fmt.Sprintf("ports[%d]: %s is also ports[%d]", i, key, j))
		} else {
			seen[key] = i
		}
	}
	return problems
}

func newProvider(o Options, s cluster.Settings, b backend, rt containers) *provider {
	return &provider{NoGrants: cluster.NoGrants{Provider: Name()}, opts: o, settings: s, b: b, rt: rt}
}

type provider struct {
	b  backend
	rt containers
	cluster.NoGrants
	settings cluster.Settings
	opts     Options
}

func (*provider) Name() string { return Name() }

// dir is where the cluster's record and kubeconfig live.
func (p *provider) dir(name string) string {
	return filepath.Join(p.settings.StateDir, "kind", name)
}

func (p *provider) ownerFile(name string) string { return filepath.Join(p.dir(name), "owner") }

// owner reads the cluster's ownership record; empty when there is none.
func (p *provider) owner(name string) (string, error) {
	b, err := os.ReadFile(p.ownerFile(name))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("kind: reading the ownership record of %q: %w", name, err)
	}
	return strings.TrimSpace(string(b)), nil
}

func (p *provider) mark(name string) error {
	if err := os.MkdirAll(p.dir(name), 0o700); err != nil {
		return fmt.Errorf("kind: recording ownership of %q: %w", name, err)
	}
	if err := os.WriteFile(p.ownerFile(name), []byte(p.settings.Owner+"\n"), 0o600); err != nil {
		return fmt.Errorf("kind: recording ownership of %q: %w", name, err)
	}
	return nil
}

func checkName(ref cluster.Ref) error {
	if ref.Name == "" {
		return &cluster.OptionsError{Provider: Name(), Problems: []string{"a kind cluster needs a name"}}
	}
	if strings.ContainsAny(ref.Name, `/\`) || ref.Name == "." || ref.Name == ".." {
		return &cluster.OptionsError{
			Provider: Name(),
			Problems: []string{fmt.Sprintf("%q is not a valid kind cluster name", ref.Name)},
		}
	}
	return nil
}

func (p *provider) exists(name string) (bool, error) {
	names, err := p.b.List()
	if err != nil {
		return false, fmt.Errorf("kind: listing clusters: %w", err)
	}
	return slices.Contains(names, name), nil
}

// connect reads a running cluster through its external kubeconfig.
func (p *provider) connect(ctx context.Context, ref cluster.Ref) (*cluster.Info, []byte, error) {
	if err := checkName(ref); err != nil {
		return nil, nil, err
	}
	ok, err := p.exists(ref.Name)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, &cluster.NotFoundError{Provider: Name(), Ref: ref}
	}
	owner, err := p.owner(ref.Name)
	if err != nil {
		return nil, nil, err
	}
	kc, err := p.b.KubeConfig(ref.Name)
	if err != nil {
		return nil, nil, fmt.Errorf("kind: the kubeconfig of %q: %w", ref.Name, err)
	}
	c, _, err := kube.Client(kc, Name())
	if err != nil {
		return nil, nil, err
	}
	id, err := kube.ID(ctx, c)
	if err != nil {
		return nil, nil, fmt.Errorf("kind: cluster %q: %w", ref.Name, err)
	}
	caps, err := kube.Discover(ctx, c)
	if err != nil {
		return nil, nil, fmt.Errorf("kind: cluster %q: %w", ref.Name, err)
	}
	if derr := discoverRegistry(ctx, c, &caps); derr != nil {
		return nil, nil, fmt.Errorf("kind: cluster %q: %w", ref.Name, derr)
	}
	return &cluster.Info{Ref: ref, Provider: Name(), ID: id, Owner: owner, Capabilities: caps}, kc, nil
}

// Lookup reports a running kind cluster. It changes nothing.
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
	ok, err := p.exists(name)
	if err != nil {
		return nil, err
	}
	if ok {
		return p.claim(ctx, req)
	}

	// The record comes first, so a half-made cluster is still ours.
	if merr := p.mark(name); merr != nil {
		return nil, merr
	}
	done := make(chan error, 1)
	go func() { done <- p.b.Create(name, p.config(), filepath.Join(p.dir(name), "kubeconfig")) }()
	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("kind: creating %q: %w", name, ctx.Err())
	case err = <-done:
	}
	if err != nil {
		return nil, fmt.Errorf("kind: creating %q: %w", name, err)
	}
	// A registry that fails halfway is labeled as ours, so Delete removes
	// it with the cluster.
	if p.opts.Registry {
		if rerr := p.ensureRegistry(ctx, name); rerr != nil {
			return nil, rerr
		}
	}
	info, err := p.Lookup(ctx, req.Ref)
	if err != nil {
		return nil, err
	}
	info.Created = true
	return info, nil
}

// claim returns a running cluster this caller owns, or adopts one it does
// not when req.Adopt. With Options.Registry, the cluster must already have
// the registry this caller made for it, which is reused; otherwise it is
// refused before anything changes, adoption included.
func (p *provider) claim(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	owner, err := p.owner(req.Ref.Name)
	if err != nil {
		return nil, err
	}
	if owner != p.settings.Owner && !req.Adopt {
		return nil, &cluster.NotOwnedError{Provider: Name(), Ref: req.Ref, Owner: owner}
	}
	if p.opts.Registry {
		if err := p.checkRegistry(req.Ref.Name); err != nil {
			return nil, err
		}
	}
	if owner != p.settings.Owner {
		if err := p.mark(req.Ref.Name); err != nil {
			return nil, err
		}
	}
	if p.opts.Registry {
		if err := p.ensureRegistry(ctx, req.Ref.Name); err != nil {
			return nil, err
		}
	}
	return p.Lookup(ctx, req.Ref)
}

// config is the cluster to create.
func (p *provider) config() createConfig {
	return createConfig{
		NodeImage: p.opts.NodeImage, Workers: p.opts.Workers, Mounts: p.opts.Mounts,
		Ports: p.opts.Ports, Registry: p.opts.Registry,
	}
}

// Delete removes the cluster when this caller's record is on it, and the
// record with it, and its registry container when this caller made one for
// it, whatever Options.Registry says now. A missing cluster is not an
// error, and its leftover record and registry are removed.
func (p *provider) Delete(_ context.Context, ref cluster.Ref) error {
	if err := checkName(ref); err != nil {
		return err
	}
	owner, err := p.owner(ref.Name)
	if err != nil {
		return err
	}
	ok, err := p.exists(ref.Name)
	if err != nil {
		return err
	}
	if !ok {
		if owner == p.settings.Owner {
			if err := p.removeRegistry(ref.Name); err != nil {
				return err
			}
			return p.forget(ref.Name)
		}
		return nil
	}
	if owner != p.settings.Owner {
		return &cluster.NotOwnedError{Provider: Name(), Ref: ref, Owner: owner}
	}
	if err := p.b.Delete(ref.Name, filepath.Join(p.dir(ref.Name), "kubeconfig")); err != nil {
		return fmt.Errorf("kind: deleting %q: %w", ref.Name, err)
	}
	if err := p.removeRegistry(ref.Name); err != nil {
		return err
	}
	return p.forget(ref.Name)
}

func (p *provider) forget(name string) error {
	if err := os.RemoveAll(p.dir(name)); err != nil {
		return fmt.Errorf("kind: removing the record of %q: %w", name, err)
	}
	return nil
}

// Open connects to a running cluster.
func (p *provider) Open(ctx context.Context, ref cluster.Ref) (cluster.Session, error) {
	info, kc, err := p.connect(ctx, ref)
	if err != nil {
		return nil, err
	}
	s := session.New(engine.Cluster{Provider: Name(), Name: ref.Name, ID: info.ID}, kc, info.Capabilities)
	return &nodeSession{Session: s, p: p, name: ref.Name}, nil
}

// nodeSession is a kind cluster's session: its nodes are containers on this
// machine, which it names (cluster.NodeAccess).
type nodeSession struct {
	*session.Session
	p    *provider
	name string
}

// Nodes implements cluster.NodeAccess.
func (s *nodeSession) Nodes(context.Context) (*cluster.Nodes, error) {
	names, err := s.p.b.ListNodes(s.name)
	if err != nil {
		return nil, fmt.Errorf("kind: listing the nodes of %q: %w", s.name, err)
	}
	runtime := s.p.opts.Runtime
	if runtime == "" {
		runtime = RuntimeDocker
	}
	return &cluster.Nodes{Runtime: runtime, Network: nodeNetwork, Names: names}, nil
}

// nodeNetwork is the network the kind library puts nodes on.
const nodeNetwork = "kind"

// Describe adds the server, version, nodes and runtime.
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
		return nil, fmt.Errorf("kind: cluster %q: %w", ref.Name, err)
	}
	runtime := p.opts.Runtime
	if runtime == "" {
		runtime = RuntimeDocker
	}
	d.Details = []cluster.Detail{{Name: "runtime", Value: runtime}}
	return d, nil
}
