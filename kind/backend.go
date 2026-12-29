// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kind

import (
	"slices"
	"strings"

	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"
	kindcluster "sigs.k8s.io/kind/pkg/cluster"
	"sigs.k8s.io/kind/pkg/log"
)

// createConfig is the cluster the provider asks the kind library for.
type createConfig struct {
	NodeImage string
	Workers   int
	Mounts    []Mount
	// Ports are published from the control-plane node only.
	Ports []Port
	// Registry points the nodes' containerd at per-registry hosts files,
	// where the provider then names the local registry.
	Registry bool
}

// backend is the part of the kind library the provider uses, so tests can
// stand in for it without a container runtime.
type backend interface {
	List() ([]string, error)
	// KubeConfig returns the cluster's kubeconfig for reaching it from this
	// machine.
	KubeConfig(name string) ([]byte, error)
	// Create makes the cluster and writes its kubeconfig to kubeconfigPath
	// only.
	Create(name string, c createConfig, kubeconfigPath string) error
	// Delete removes the cluster and its entry from kubeconfigPath only.
	Delete(name, kubeconfigPath string) error
	// ListNodes returns the cluster's node containers, the control plane
	// first, then the rest sorted.
	ListNodes(name string) ([]string, error)
}

// library is the kind library, with the runtime named rather than detected
// and its logging discarded.
type library struct {
	p *kindcluster.Provider
}

func libraryBackend(runtime string) backend {
	opt := kindcluster.ProviderWithDocker()
	if runtime == RuntimePodman {
		opt = kindcluster.ProviderWithPodman()
	}
	return library{p: kindcluster.NewProvider(opt, kindcluster.ProviderWithLogger(log.NoopLogger{}))}
}

func (l library) List() ([]string, error) { return l.p.List() }

func (l library) KubeConfig(name string) ([]byte, error) {
	kc, err := l.p.KubeConfig(name, false)
	return []byte(kc), err
}

func (l library) Create(name string, c createConfig, kubeconfigPath string) error {
	cfg := &v1alpha4.Cluster{
		TypeMeta: v1alpha4.TypeMeta{Kind: "Cluster", APIVersion: "kind.x-k8s.io/v1alpha4"},
		Nodes:    []v1alpha4.Node{{Role: v1alpha4.ControlPlaneRole}},
	}
	for range c.Workers {
		cfg.Nodes = append(cfg.Nodes, v1alpha4.Node{Role: v1alpha4.WorkerRole})
	}
	for i := range cfg.Nodes {
		cfg.Nodes[i].ExtraMounts = extraMounts(c.Mounts)
	}
	cfg.Nodes[0].ExtraPortMappings = portMappings(c.Ports)
	if c.Registry {
		cfg.ContainerdConfigPatches = []string{containerdRegistryPatch()}
	}
	opts := []kindcluster.CreateOption{
		kindcluster.CreateWithV1Alpha4Config(cfg),
		kindcluster.CreateWithKubeconfigPath(kubeconfigPath),
		kindcluster.CreateWithWaitForReady(readyTimeout),
		kindcluster.CreateWithDisplayUsage(false),
		kindcluster.CreateWithDisplaySalutation(false),
	}
	if c.NodeImage != "" {
		opts = append(opts, kindcluster.CreateWithNodeImage(c.NodeImage))
	}
	return l.p.Create(name, opts...)
}

func (l library) Delete(name, kubeconfigPath string) error { return l.p.Delete(name, kubeconfigPath) }

// extraMounts are the mounts as the kind library takes them.
func extraMounts(ms []Mount) []v1alpha4.Mount {
	out := make([]v1alpha4.Mount, 0, len(ms))
	for _, m := range ms {
		to := m.ContainerPath
		if to == "" {
			to = m.HostPath
		}
		out = append(out, v1alpha4.Mount{HostPath: m.HostPath, ContainerPath: to, Readonly: m.ReadOnly})
	}
	return out
}

// portMappings are the ports as the kind library takes them, on
// 127.0.0.1 and TCP unless a port says otherwise.
func portMappings(ps []Port) []v1alpha4.PortMapping {
	out := make([]v1alpha4.PortMapping, 0, len(ps))
	for _, p := range ps {
		addr := p.ListenAddress
		if addr == "" {
			addr = localhost
		}
		proto := v1alpha4.PortMappingProtocolTCP
		if strings.EqualFold(p.Protocol, ProtocolUDP) {
			proto = v1alpha4.PortMappingProtocolUDP
		}
		out = append(out, v1alpha4.PortMapping{
			ContainerPort: int32(p.ContainerPort), //nolint:gosec // New checks 1 to 65535
			HostPort:      int32(p.HostPort),      //nolint:gosec // New checks 1 to 65535
			ListenAddress: addr,
			Protocol:      proto,
		})
	}
	return out
}

func (l library) ListNodes(name string) ([]string, error) {
	ns, err := l.p.ListNodes(name)
	if err != nil {
		return nil, err
	}
	var control, workers []string
	for _, n := range ns {
		role, rerr := n.Role()
		if rerr != nil {
			return nil, rerr
		}
		if role == "control-plane" {
			control = append(control, n.String())
		} else {
			workers = append(workers, n.String())
		}
	}
	slices.Sort(control)
	slices.Sort(workers)
	return append(control, workers...), nil
}
