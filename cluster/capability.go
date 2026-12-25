// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"fmt"
	"slices"
	"strings"
)

// Capabilities are what a cluster offers: typed facts its provider reports,
// never guessed from a name. The zero value is a plain cluster that offers
// nothing optional.
type Capabilities struct {
	// Registry is where images are pushed for the cluster to pull. Nil
	// means none.
	Registry *ImageRegistry
	// WorkloadIdentity is nil when the cluster cannot give a workload a
	// cloud identity, and then [Provider.Grant] is unsupported.
	WorkloadIdentity *WorkloadIdentity
	// LoadBalancer is how Services of type LoadBalancer are served.
	LoadBalancer LoadBalancer
	// IngressClass is the IngressClass to use. Empty means none, unless
	// DefaultIngress is set.
	IngressClass string
	// NodeGroups are the groups of alike nodes a workload can be placed
	// on. Empty means every node is alike.
	NodeGroups []NodeGroup
	// Layered is true when the cluster runs inside a host cluster, so some
	// objects belong on the host ([Session.Host]).
	Layered bool
	// DefaultIngress is true when an Ingress that names no class is
	// served.
	DefaultIngress bool
	// StorageClasses are the StorageClasses a PersistentVolumeClaim may
	// name, sorted. Empty means none.
	StorageClasses []string
	// DefaultStorageClass is the StorageClass a claim that names none
	// gets. Empty means such a claim is never bound.
	DefaultStorageClass string
	// Zones are the zones the cluster's nodes are in, from their
	// topology.kubernetes.io/zone labels, sorted. Empty means no node says.
	Zones []string
}

// Validate reports every inconsistency in c as a [*CapabilitiesError], or
// nil.
func (c Capabilities) Validate() error {
	var problems []string
	if c.Registry != nil && c.Registry.Push == "" {
		problems = append(problems, "the image registry has no push host")
	}
	switch c.LoadBalancer {
	case LoadBalancerNone, LoadBalancerProvided:
	default:
		problems = append(problems, fmt.Sprintf("unknown load-balancer mode %q", c.LoadBalancer))
	}
	if w := c.WorkloadIdentity; w != nil {
		if w.Request != IdentityByAnnotation && w.Request != IdentityByAssociation {
			problems = append(problems, fmt.Sprintf("unknown workload identity request %q", w.Request))
		}
		if w.FailMode != FailClosed && w.FailMode != FailOpen {
			problems = append(problems, fmt.Sprintf("unknown workload identity fail mode %q", w.FailMode))
		}
	}
	if c.DefaultStorageClass != "" && !slices.Contains(c.StorageClasses, c.DefaultStorageClass) {
		problems = append(
			problems,
			fmt.Sprintf("the default StorageClass %q is not one of the StorageClasses", c.DefaultStorageClass),
		)
	}
	seen := map[string]bool{}
	for _, g := range c.NodeGroups {
		switch {
		case g.Name == "":
			problems = append(problems, "a node group has no name")
		case seen[g.Name]:
			problems = append(problems, fmt.Sprintf("node group %q is listed twice", g.Name))
		}
		seen[g.Name] = true
		for _, taint := range g.Taints {
			if !validTaint(taint) {
				problems = append(problems, fmt.Sprintf("node group %q: taint %q is not key=value:Effect", g.Name, taint))
			}
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return &CapabilitiesError{Problems: problems}
}

// validTaint reports whether t is "key[=value]:Effect" with a known effect.
func validTaint(t string) bool {
	kv, effect, ok := strings.Cut(t, ":")
	if !ok {
		return false
	}
	key, _, _ := strings.Cut(kv, "=")
	if key == "" {
		return false
	}
	switch effect {
	case "NoSchedule", "PreferNoSchedule", "NoExecute":
		return true
	}
	return false
}

// LoadBalancer is how a cluster serves Services of type LoadBalancer.
type LoadBalancer string

// The load-balancer modes.
const (
	// LoadBalancerNone means a LoadBalancer Service never gets an address.
	LoadBalancerNone LoadBalancer = ""
	// LoadBalancerProvided means a controller assigns addresses.
	LoadBalancerProvided LoadBalancer = "provided"
)

// ImageRegistry is an image registry a cluster pulls from.
type ImageRegistry struct {
	// Push is the host[:port] to push to from the caller's machine.
	Push string
	// Pull is the host[:port] nodes pull from. Empty means Push.
	Pull string
}

// WorkloadIdentity says how a cluster gives workloads a cloud identity.
type WorkloadIdentity struct {
	// Request is how a workload asks for one.
	Request IdentityRequest
	// FailMode is what happens to a pod when the component that injects
	// the identity is unavailable.
	FailMode FailMode
}

// IdentityRequest is how a workload asks for a cloud identity.
type IdentityRequest string

// The ways to request a workload identity.
const (
	// IdentityByAnnotation annotates the ServiceAccount with the role.
	IdentityByAnnotation IdentityRequest = "annotation"
	// IdentityByAssociation needs [Provider.Grant] to associate the
	// ServiceAccount with the role outside the cluster's objects.
	IdentityByAssociation IdentityRequest = "association"
)

// FailMode is what happens to a pod when a cluster's admission component
// for a feature is unavailable.
type FailMode string

// The fail modes.
const (
	// FailClosed means the pod is refused.
	FailClosed FailMode = "closed"
	// FailOpen means the pod is admitted without the feature.
	FailOpen FailMode = "open"
)

// NodeGroup is a group of alike nodes.
type NodeGroup struct {
	// Labels select the group's nodes.
	Labels map[string]string
	// Name is how a workload names the group.
	Name string
	// Taints a workload must tolerate to land on the group, as
	// "key=value:Effect".
	Taints []string
}
