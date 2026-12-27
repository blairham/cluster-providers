// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks_test

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/conformance"
	"github.com/blairham/cluster-providers/eks"
)

// realEnv turns on the test against a real EKS cluster, which must exist:
// without create, the provider never makes one. It runs in CI's EKS workflow only, on a
// manual or nightly trigger.
const realEnv = "CLUSTER_PROVIDERS_REAL_EKS"

// TestRealConformance runs the suite against the EKS cluster named by
// EKS_CLUSTER in EKS_REGION. The same cluster is the unowned one: the
// provider owns no cluster. With EKS_GRANT_ROLE, the suite also makes and
// revokes a Pod Identity association for that role.
//
// A test program may read the environment and AWS's shared files; the
// library may not, so the test gives the driver a loader that does.
func TestRealConformance(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("set " + realEnv + "=1, EKS_CLUSTER and EKS_REGION to attach to a real EKS cluster")
	}
	name, region := os.Getenv("EKS_CLUSTER"), os.Getenv("EKS_REGION")
	if name == "" || region == "" {
		t.Fatal("EKS_CLUSTER and EKS_REGION name the cluster")
	}
	load := func(ctx context.Context, region, profile string) (aws.Config, error) {
		opts := []func(*config.LoadOptions) error{config.WithRegion(region)}
		if profile != "" {
			opts = append(opts, config.WithSharedConfigProfile(profile))
		}
		return config.LoadDefaultConfig(ctx, opts...)
	}
	ref := cluster.Ref{Name: name}
	h := conformance.Harness{
		Driver:   eks.Driver(load),
		Options:  &eks.Options{Region: region},
		Ref:      ref,
		Unowned:  ref,
		Settings: cluster.Settings{Owner: "conformance"},
	}
	if role := os.Getenv("EKS_GRANT_ROLE"); role != "" {
		h.Grant = cluster.Grant{Namespace: "default", ServiceAccount: "cluster-providers-conformance", Role: role}
	}
	conformance.Provider(t, h)
}

// realCreateEnv turns on the test that creates a real EKS cluster and
// deletes it, which spends money. It runs in CI's EKS workflow only, when
// the repository opts in.
const realCreateEnv = "CLUSTER_PROVIDERS_REAL_EKS_CREATE"

// TestRealCreateConformance runs the suite with create on, so the suite
// creates a cluster in EKS_REGION, with one node group and the Pod Identity
// agent, and deletes it. EKS_CREATE_ROLE_ARN is the cluster's role,
// EKS_CREATE_NODE_ROLE_ARN its nodes', and EKS_CREATE_SUBNETS the subnets,
// comma-separated. EKS_CLUSTER, when set, is the unowned cluster the
// provider must refuse to delete or adopt.
func TestRealCreateConformance(t *testing.T) {
	if os.Getenv(realCreateEnv) == "" {
		t.Skip("set " + realCreateEnv + "=1 and the EKS_CREATE_* variables to create and delete a real EKS cluster")
	}
	region, role, nodeRole := os.Getenv(
		"EKS_REGION",
	), os.Getenv(
		"EKS_CREATE_ROLE_ARN",
	), os.Getenv(
		"EKS_CREATE_NODE_ROLE_ARN",
	)
	subnets := strings.Split(os.Getenv("EKS_CREATE_SUBNETS"), ",")
	if region == "" || role == "" || nodeRole == "" || len(subnets) < 2 {
		t.Fatal(
			"EKS_REGION, EKS_CREATE_ROLE_ARN, EKS_CREATE_NODE_ROLE_ARN and two or more EKS_CREATE_SUBNETS name what to create",
		)
	}
	load := func(ctx context.Context, region, profile string) (aws.Config, error) {
		opts := []func(*config.LoadOptions) error{config.WithRegion(region)}
		if profile != "" {
			opts = append(opts, config.WithSharedConfigProfile(profile))
		}
		return config.LoadDefaultConfig(ctx, opts...)
	}
	h := conformance.Harness{
		Driver: eks.Driver(load),
		Options: &eks.Options{
			Region: region, RoleARN: role, Subnets: subnets, Create: true, PodIdentity: true,
			NodeGroups: []eks.NodeGroupOptions{{Name: "general", NodeRoleARN: nodeRole, Min: 1, Desired: 1, Max: 1}},
		},
		Ref:      cluster.Ref{Name: "conformance-" + strconv.FormatInt(time.Now().Unix(), 36)},
		Settings: cluster.Settings{Owner: "conformance"},
		// Creating a cluster and its node group takes most of half an
		// hour, and deleting them nearly as long.
		Timeout: 45 * time.Minute,
	}
	if name := os.Getenv("EKS_CLUSTER"); name != "" {
		h.Unowned = cluster.Ref{Name: name}
	}
	if grant := os.Getenv("EKS_GRANT_ROLE"); grant != "" {
		h.Grant = cluster.Grant{Namespace: "default", ServiceAccount: "cluster-providers-conformance", Role: grant}
	}
	conformance.Provider(t, h)
}
