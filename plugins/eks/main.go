// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command eks is the EKS provider as a plugin, published at
// cluster/provider/eks: package eks's driver, served with plugin/serve. A
// host launches it; run by hand, it says so and exits.
//
// The library never loads AWS configuration; a program that registers its
// driver does, and this is that program. It loads it the way the SDK
// does, from this process's environment and AWS's shared files, for the
// options' region and profile. The host decides that environment: it is
// the one the host launches the plugin with, never the host's own unless
// the host passes it on.
package main

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/blairham/cluster-providers/eks"
	"github.com/blairham/cluster-providers/plugin/serve"
)

func main() { serve.Provider(eks.Driver(load)) }

// load is the driver's eks.LoadConfig.
func load(ctx context.Context, region, profile string) (aws.Config, error) {
	opts := []func(*config.LoadOptions) error{config.WithRegion(region)}
	if profile != "" {
		opts = append(opts, config.WithSharedConfigProfile(profile))
	}
	return config.LoadDefaultConfig(ctx, opts...)
}
