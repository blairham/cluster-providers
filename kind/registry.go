// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kind

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/kube"
)

// Labels on a cluster's registry container. Unlike the cluster, whose
// ownership is the record under the state directory, the registry is a
// container of its own that kind knows nothing about, so its labels are its
// ownership: Delete removes it only when both name this cluster and this
// caller.
const (
	// LabelCluster holds the name of the cluster the registry serves.
	LabelCluster = "io.github.blairham.cluster-providers.kind.cluster"
	// LabelOwner holds the owner that created it.
	LabelOwner = "io.github.blairham.cluster-providers.kind.owner"
)

const (
	// registryImage is the registry the provider runs.
	registryImage = "registry:2"
	// registryPort is the port the registry listens on in its container.
	registryPort = 5000
	// certsDir is where the nodes' containerd looks for per-registry hosts
	// files; the cluster is created with its config_path pointing here.
	certsDir = "/etc/containerd/certs.d"
	// hostingNamespace and hostingName are the KEP-1755 ConfigMap that tells
	// tools in the cluster where the local registry is.
	hostingNamespace = "kube-public"
	hostingName      = "local-registry-hosting"
	hostingKey       = "localRegistryHosting.v1"
	hostingHelp      = "https://kind.sigs.k8s.io/docs/user/local-registry/"
	// managedBy marks the ConfigMap with the owner, like everything else this
	// module puts in a cluster.
	managedBy = "app.kubernetes.io/managed-by"
)

// containerdRegistryPatch points the nodes' containerd at certsDir, as the
// kind documentation's local registry recipe does.
func containerdRegistryPatch() string {
	return "[plugins.\"io.containerd.grpc.v1.cri\".registry]\n  config_path = \"" + certsDir + "\"\n"
}

// registryName is what a cluster's registry container is called; nodes
// reach it by this name on the kind network.
func registryName(clusterName string) string { return clusterName + "-registry" }

// ErrRegistry is the sentinel a [*RegistryError] matches.
const ErrRegistry cluster.Error = "kind: local registry unavailable"

// RegistryError means Ensure was asked for a local registry it will not
// provide: the cluster exists without one this caller made, or a container
// with the registry's name belongs to someone else. Nothing is changed.
type RegistryError struct {
	Cluster   string
	Container string
	Reason    string
}

func (e *RegistryError) Error() string {
	return fmt.Sprintf("kind: cluster %q: local registry %q: %s", e.Cluster, e.Container, e.Reason)
}

// Is matches [ErrRegistry].
func (e *RegistryError) Is(target error) bool { return target == ErrRegistry }

// errNoContainer is Inspect's answer for a container that does not exist.
const errNoContainer cluster.Error = "no such container"

// container is a container as the provider sees it.
type container struct {
	Labels map[string]string
	// Networks are the networks it is connected to.
	Networks []string
	// HostPort is the host port the registry's port is published on; 0
	// when it is not published.
	HostPort int
	Running  bool
}

// containers is the part of the container runtime the registry needs, so
// tests can stand in for it.
type containers interface {
	// Inspect returns the named container, or errNoContainer.
	Inspect(name string) (*container, error)
	// RunRegistry starts a registry container that always restarts,
	// publishing its port on 127.0.0.1:hostPort, on the network.
	RunRegistry(name, network string, labels map[string]string, hostPort int) error
	Start(name string) error
	Connect(network, name string) error
	// Remove removes the container, running or not.
	Remove(name string) error
	// WriteFile writes data to path in the node container, making its
	// directory.
	WriteFile(node, path string, data []byte) error
}

// owns reports whether c is the registry this caller made for the cluster.
func (p *provider) owns(c *container, name string) bool {
	return c.Labels[LabelCluster] == name && c.Labels[LabelOwner] == p.settings.Owner
}

func notOwnedRegistry(name string) error {
	return &RegistryError{
		Cluster:   name,
		Container: registryName(name),
		Reason:    "the container was not created by this caller for this cluster",
	}
}

// checkRegistry refuses, before anything changes, a running cluster whose
// registry Ensure cannot reuse: none (a registry is set up only when the
// provider creates the cluster, since only then are the nodes' containerd
// configured for it), or one this caller did not make.
func (p *provider) checkRegistry(name string) error {
	c, err := p.rt.Inspect(registryName(name))
	switch {
	case errors.Is(err, errNoContainer):
		return &RegistryError{
			Cluster:   name,
			Container: registryName(name),
			Reason:    "the cluster has none; a registry is set up only when the provider creates the cluster, so delete it and ensure it again",
		}
	case err != nil:
		return fmt.Errorf("kind: inspecting the registry of %q: %w", name, err)
	case !p.owns(c, name):
		return notOwnedRegistry(name)
	}
	return nil
}

// ensureRegistry runs the cluster's registry, or reuses the one this caller
// made, then points every node at it and publishes where it is. Every step
// is idempotent.
func (p *provider) ensureRegistry(ctx context.Context, name string) error {
	port, err := p.runRegistry(ctx, name)
	if err != nil {
		return err
	}
	host := net.JoinHostPort("localhost", strconv.Itoa(port))
	if perr := p.pointNodes(name, host); perr != nil {
		return perr
	}
	return p.publishHosting(ctx, name, host)
}

// runRegistry makes sure the cluster's registry container runs on the kind
// network, and returns its host port.
func (p *provider) runRegistry(ctx context.Context, name string) (int, error) {
	rname := registryName(name)
	c, err := p.rt.Inspect(rname)
	switch {
	case errors.Is(err, errNoContainer):
		if c, err = p.startRegistry(ctx, name); err != nil {
			return 0, err
		}
	case err != nil:
		return 0, fmt.Errorf("kind: inspecting the registry of %q: %w", name, err)
	case !p.owns(c, name):
		return 0, notOwnedRegistry(name)
	}
	if !c.Running {
		if serr := p.rt.Start(rname); serr != nil {
			return 0, fmt.Errorf("kind: starting the registry of %q: %w", name, serr)
		}
	}
	if !slices.Contains(c.Networks, nodeNetwork) {
		if cerr := p.rt.Connect(nodeNetwork, rname); cerr != nil {
			return 0, fmt.Errorf("kind: connecting the registry of %q to the %s network: %w", name, nodeNetwork, cerr)
		}
	}
	if c.HostPort == 0 {
		return 0, &RegistryError{Cluster: name, Container: rname, Reason: "its port is not published on this machine"}
	}
	return c.HostPort, nil
}

// startRegistry runs a new registry container for the cluster, labeled as
// this caller's, on a free port.
func (p *provider) startRegistry(ctx context.Context, name string) (*container, error) {
	rname := registryName(name)
	port, err := freePort(ctx)
	if err != nil {
		return nil, fmt.Errorf("kind: choosing a port for the registry of %q: %w", name, err)
	}
	labels := map[string]string{LabelCluster: name, LabelOwner: p.settings.Owner}
	if rerr := p.rt.RunRegistry(rname, nodeNetwork, labels, port); rerr != nil {
		return nil, fmt.Errorf("kind: starting the registry of %q: %w", name, rerr)
	}
	c, err := p.rt.Inspect(rname)
	if err != nil {
		return nil, fmt.Errorf("kind: inspecting the registry of %q after starting it: %w", name, err)
	}
	return c, nil
}

// pointNodes makes every node's containerd send host to the registry.
func (p *provider) pointNodes(name, host string) error {
	nodes, err := p.b.ListNodes(name)
	if err != nil {
		return fmt.Errorf("kind: listing the nodes of %q: %w", name, err)
	}
	hosts := fmt.Appendf(nil, "[host.\"http://%s:%d\"]\n", registryName(name), registryPort)
	for _, n := range nodes {
		if werr := p.rt.WriteFile(n, certsDir+"/"+host+"/hosts.toml", hosts); werr != nil {
			return fmt.Errorf("kind: pointing node %s at the registry: %w", n, werr)
		}
	}
	return nil
}

// publishHosting creates or updates the KEP-1755 ConfigMap naming host.
func (p *provider) publishHosting(ctx context.Context, name, host string) error {
	kc, err := p.b.KubeConfig(name)
	if err != nil {
		return fmt.Errorf("kind: the kubeconfig of %q: %w", name, err)
	}
	c, _, err := kube.Client(kc, Name())
	if err != nil {
		return err
	}
	data, err := yaml.Marshal(map[string]string{"host": host, "help": hostingHelp})
	if err != nil {
		return fmt.Errorf("kind: %w", err)
	}
	want := map[string]string{hostingKey: string(data)}
	cms := c.CoreV1().ConfigMaps(hostingNamespace)
	cm, err := cms.Get(ctx, hostingName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		_, err = cms.Create(ctx, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Name: hostingName, Namespace: hostingNamespace,
				Labels: map[string]string{managedBy: p.settings.Owner},
			},
			Data: want,
		}, metav1.CreateOptions{})
	case err != nil:
	case cm.Data[hostingKey] != want[hostingKey]:
		cm.Data = want
		_, err = cms.Update(ctx, cm, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("kind: publishing the registry of %q in %s/%s: %w", name, hostingNamespace, hostingName, err)
	}
	return nil
}

// discoverRegistry sets caps.Registry from the KEP-1755 ConfigMap, the
// cluster's own account of its local registry. None, one the caller may not
// read, or one that names no host leaves it unset.
func discoverRegistry(ctx context.Context, c kubernetes.Interface, caps *cluster.Capabilities) error {
	cm, err := c.CoreV1().ConfigMaps(hostingNamespace).Get(ctx, hostingName, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err), apierrors.IsForbidden(err):
		return nil
	case err != nil:
		return fmt.Errorf("reading %s/%s: %w", hostingNamespace, hostingName, err)
	}
	var v struct {
		Host string `json:"host"`
	}
	if uerr := yaml.Unmarshal([]byte(cm.Data[hostingKey]), &v); uerr == nil && v.Host != "" {
		caps.Registry = &cluster.ImageRegistry{Push: v.Host, Pull: v.Host}
	}
	return nil
}

// removeRegistry removes the cluster's registry container when this caller
// made it for the cluster, and leaves any other container alone.
func (p *provider) removeRegistry(name string) error {
	rname := registryName(name)
	c, err := p.rt.Inspect(rname)
	switch {
	case errors.Is(err, errNoContainer):
		return nil
	case err != nil:
		return fmt.Errorf("kind: inspecting the registry of %q: %w", name, err)
	case !p.owns(c, name):
		return nil
	}
	if rerr := p.rt.Remove(rname); rerr != nil {
		return fmt.Errorf("kind: removing the registry of %q: %w", name, rerr)
	}
	return nil
}

// freePort returns a port on 127.0.0.1 that nothing listens on now. The
// registry is published on a fixed port rather than one the runtime picks,
// so a restarted registry keeps it.
func freePort(ctx context.Context) (int, error) {
	l, err := new(net.ListenConfig).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	addr, ok := l.Addr().(*net.TCPAddr)
	if cerr := l.Close(); cerr != nil {
		return 0, cerr
	}
	if !ok {
		return 0, fmt.Errorf("listener address %v is not TCP", l.Addr())
	}
	return addr.Port, nil
}
