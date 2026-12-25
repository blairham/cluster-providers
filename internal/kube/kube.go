// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kube holds the cluster reads every provider in this module needs:
// a cluster's stable ID, what it can tell about its own capabilities, and its
// nodes and version for a description.
package kube

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/cluster-providers/cluster"
)

// defaultIngressClass marks a cluster's default IngressClass.
const defaultIngressClass = "ingressclass.kubernetes.io/is-default-class"

// rolePrefix starts a node's role labels.
const rolePrefix = "node-role.kubernetes.io/"

// Client makes a clientset from a kubeconfig, refusing skip-verify. Nothing
// but the bytes given is read.
func Client(kubeconfig []byte, provider string) (kubernetes.Interface, *rest.Config, error) {
	cfg, err := clientcmd.RESTConfigFromKubeConfig(kubeconfig)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: reading the kubeconfig: %w", provider, err)
	}
	if cfg.Insecure {
		return nil, nil, &cluster.InsecureError{Provider: provider}
	}
	cfg.WarningHandler = rest.NoWarnings{}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", provider, err)
	}
	return c, cfg, nil
}

// ID returns the UID of the kube-system namespace, which lives exactly as
// long as the cluster.
func ID(ctx context.Context, c kubernetes.Interface) (string, error) {
	ns, err := c.CoreV1().Namespaces().Get(ctx, metav1.NamespaceSystem, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("reading the cluster's ID: %w", err)
	}
	return string(ns.UID), nil
}

// Discover reads what a cluster says about itself: its default
// IngressClass, or its only one. Everything it cannot read stays unset,
// which means "not offered".
func Discover(ctx context.Context, c kubernetes.Interface) (cluster.Capabilities, error) {
	var caps cluster.Capabilities
	list, err := c.NetworkingV1().IngressClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return caps, fmt.Errorf("listing IngressClasses: %w", err)
	}
	var names, defaults []string
	for _, ic := range list.Items {
		names = append(names, ic.Name)
		if ic.Annotations[defaultIngressClass] == "true" {
			defaults = append(defaults, ic.Name)
		}
	}
	slices.Sort(defaults)
	switch {
	case len(defaults) > 0:
		caps.IngressClass = defaults[0]
	case len(names) == 1:
		caps.IngressClass = names[0]
	}
	if serr := discoverStorage(ctx, c, &caps); serr != nil {
		return caps, serr
	}
	nodes, err := c.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return caps, fmt.Errorf("listing nodes: %w", err)
	}
	for i := range nodes.Items {
		if z := nodes.Items[i].Labels[zoneLabel]; z != "" && !slices.Contains(caps.Zones, z) {
			caps.Zones = append(caps.Zones, z)
		}
	}
	slices.Sort(caps.Zones)
	return caps, nil
}

// zoneLabel is the well-known label a node's zone is in.
const zoneLabel = "topology.kubernetes.io/zone"

// defaultStorageClass is the annotation that makes a StorageClass the
// default.
const defaultStorageClass = "storageclass.kubernetes.io/is-default-class"

// discoverStorage fills in the cluster's StorageClasses and its default:
// with more than one marked, the API server gives a claim the newest, as it
// does.
func discoverStorage(ctx context.Context, c kubernetes.Interface, caps *cluster.Capabilities) error {
	list, err := c.StorageV1().StorageClasses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing StorageClasses: %w", err)
	}
	var newest metav1.Time
	for _, sc := range list.Items {
		caps.StorageClasses = append(caps.StorageClasses, sc.Name)
		if sc.Annotations[defaultStorageClass] != "true" {
			continue
		}
		if caps.DefaultStorageClass == "" || newest.Before(&sc.CreationTimestamp) ||
			(newest.Equal(&sc.CreationTimestamp) && sc.Name < caps.DefaultStorageClass) {
			caps.DefaultStorageClass, newest = sc.Name, sc.CreationTimestamp
		}
	}
	slices.Sort(caps.StorageClasses)
	return nil
}

// Describe fills in the server, version and nodes of d.
func Describe(ctx context.Context, c kubernetes.Interface, cfg *rest.Config, d *cluster.Description) error {
	d.Server = cfg.Host
	v, err := c.Discovery().ServerVersion()
	if err != nil {
		return fmt.Errorf("reading the server version: %w", err)
	}
	d.Version = v.GitVersion
	nodes, err := c.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("listing nodes: %w", err)
	}
	for i := range nodes.Items {
		d.Nodes = append(d.Nodes, node(&nodes.Items[i]))
	}
	slices.SortFunc(d.Nodes, func(a, b cluster.Node) int { return strings.Compare(a.Name, b.Name) })
	return nil
}

func node(n *corev1.Node) cluster.Node {
	out := cluster.Node{Name: n.Name, Labels: n.Labels}
	for k := range n.Labels {
		if role, ok := strings.CutPrefix(k, rolePrefix); ok && role != "" {
			out.Roles = append(out.Roles, role)
		}
	}
	slices.Sort(out.Roles)
	return out
}
