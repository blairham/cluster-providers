// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster_test

import (
	"errors"
	"testing"

	"github.com/blairham/cluster-providers/cluster"
)

func TestCapabilitiesValidate(t *testing.T) {
	good := cluster.Capabilities{
		Registry:            &cluster.ImageRegistry{Push: "localhost:5001"},
		WorkloadIdentity:    &cluster.WorkloadIdentity{Request: cluster.IdentityByAssociation, FailMode: cluster.FailClosed},
		LoadBalancer:        cluster.LoadBalancerProvided,
		StorageClasses:      []string{"gp3", "standard"},
		DefaultStorageClass: "gp3",
		NodeGroups: []cluster.NodeGroup{
			{Name: "general"},
			{Name: "gpu", Taints: []string{"gpu=true:NoSchedule", "spot:PreferNoSchedule"}},
		},
	}
	if err := good.Validate(); err != nil {
		t.Errorf("consistent capabilities: %v", err)
	}
	if err := (cluster.Capabilities{}).Validate(); err != nil {
		t.Errorf("the zero value: %v", err)
	}

	bad := cluster.Capabilities{
		Registry:            &cluster.ImageRegistry{},
		WorkloadIdentity:    &cluster.WorkloadIdentity{Request: "magic", FailMode: "maybe"},
		LoadBalancer:        "metal",
		StorageClasses:      []string{"standard"},
		DefaultStorageClass: "gp3",
		NodeGroups: []cluster.NodeGroup{
			{Name: ""},
			{Name: "a"},
			{Name: "a", Taints: []string{"novalue", "=x:NoSchedule", "k=v:Sometimes"}},
		},
	}
	err := bad.Validate()
	var ce *cluster.CapabilitiesError
	if !errors.As(err, &ce) {
		t.Fatalf("got %v, want a *CapabilitiesError", err)
	}
	// Every problem is reported, not only the first.
	if want := 10; len(ce.Problems) != want {
		t.Errorf("%d problems, want %d: %q", len(ce.Problems), want, ce.Problems)
	}
}

func TestNoGrantsIsUnsupported(t *testing.T) {
	n := cluster.NoGrants{Provider: "p"}
	ref := cluster.Ref{Name: "c"}
	g := cluster.Grant{Namespace: "ns", ServiceAccount: "sa", Role: "r"}
	for name, err := range map[string]error{
		"Grant":  n.Grant(t.Context(), ref, g),
		"Revoke": n.Revoke(t.Context(), ref, g),
	} {
		if !errors.Is(err, cluster.ErrUnsupported) {
			t.Errorf("%s: %v, want ErrUnsupported", name, err)
		}
	}
	if _, err := n.Grants(t.Context(), ref); !errors.Is(err, cluster.ErrUnsupported) {
		t.Errorf("Grants: %v, want ErrUnsupported", err)
	}
}
