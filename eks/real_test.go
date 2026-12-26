// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package eks_test

import (
	"context"
	"os"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/conformance"
	"github.com/blairham/cluster-providers/eks"
)

// realEnv turns on the test against a real EKS cluster, which must exist:
// the provider never makes one. It runs in CI's EKS workflow only, on a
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
