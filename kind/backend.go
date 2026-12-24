// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kind

import (
	"sigs.k8s.io/kind/pkg/apis/config/v1alpha4"
	kindcluster "sigs.k8s.io/kind/pkg/cluster"
	"sigs.k8s.io/kind/pkg/log"
)

// Config is the cluster the provider asks the kind library for.
type Config struct {
	// Labels go on every node.
	Labels    map[string]string
	NodeImage string
	Workers   int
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
	Create(name string, c Config, kubeconfigPath string) error
	// Delete removes the cluster and its entry from kubeconfigPath only.
	Delete(name, kubeconfigPath string) error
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

func (l library) Create(name string, c Config, kubeconfigPath string) error {
	cfg := &v1alpha4.Cluster{
		TypeMeta: v1alpha4.TypeMeta{Kind: "Cluster", APIVersion: "kind.x-k8s.io/v1alpha4"},
		Nodes:    []v1alpha4.Node{{Role: v1alpha4.ControlPlaneRole, Labels: c.Labels}},
	}
	for range c.Workers {
		cfg.Nodes = append(cfg.Nodes, v1alpha4.Node{Role: v1alpha4.WorkerRole, Labels: c.Labels})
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
