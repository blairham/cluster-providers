// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks

import (
	"context"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/blairham/cluster-providers/cluster"
)

// nodePoolLabel is the label Karpenter puts on the nodes it makes for a
// NodePool. A nodeSelector on it places a pod on the pool's nodes, and makes
// Karpenter launch one when the pool has none.
const nodePoolLabel = "karpenter.sh/nodepool"

// nodePoolsResource is Karpenter's NodePool, which EKS Auto Mode uses too.
func nodePoolsResource() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "karpenter.sh", Version: "v1", Resource: "nodepools"}
}

// nodePools lists Karpenter's NodePools as node groups, sorted by name, and
// reports whether any of them can make a Linux node. A cluster without
// Karpenter has none.
func nodePools(ctx context.Context, cfg *rest.Config, name string) ([]cluster.NodeGroup, bool, error) {
	dc, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, false, fmt.Errorf("eks: cluster %q: %w", name, err)
	}
	list, err := dc.Resource(nodePoolsResource()).List(ctx, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("eks: listing the Karpenter NodePools of %q: %w", name, err)
	}
	groups := make([]cluster.NodeGroup, 0, len(list.Items))
	linux := false
	for _, item := range list.Items {
		var pool nodePool
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(item.Object, &pool); err != nil {
			return nil, false, fmt.Errorf("eks: reading NodePool %q of %q: %w", item.GetName(), name, err)
		}
		spec := pool.Spec.Template.Spec
		g := cluster.NodeGroup{Name: item.GetName(), Labels: map[string]string{nodePoolLabel: item.GetName()}}
		for _, t := range spec.Taints {
			kv := t.Key
			if t.Value != "" {
				kv += "=" + t.Value
			}
			g.Taints = append(g.Taints, kv+":"+string(t.Effect))
		}
		linux = linux || makesLinux(spec.Requirements)
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b cluster.NodeGroup) int { return strings.Compare(a.Name, b.Name) })
	return groups, linux, nil
}

// nodePool is the part of a Karpenter NodePool read here.
type nodePool struct {
	Spec struct {
		Template struct {
			Spec struct {
				Taints       []corev1.Taint                   `json:"taints"`
				Requirements []corev1.NodeSelectorRequirement `json:"requirements"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// makesLinux reports whether a NodePool with these requirements may make a
// Linux node: they do not rule out kubernetes.io/os=linux.
func makesLinux(reqs []corev1.NodeSelectorRequirement) bool {
	for _, r := range reqs {
		if r.Key != corev1.LabelOSStable {
			continue
		}
		switch r.Operator {
		case corev1.NodeSelectorOpIn:
			if !slices.Contains(r.Values, "linux") {
				return false
			}
		case corev1.NodeSelectorOpNotIn:
			if slices.Contains(r.Values, "linux") {
				return false
			}
		case corev1.NodeSelectorOpDoesNotExist:
			return false
		}
	}
	return true
}
