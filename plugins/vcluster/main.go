// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command vcluster is the layered vcluster provider as a plugin, published
// at cluster/provider/vcluster: package vcluster's driver, served with
// plugin/serve. Its host cluster stays in the host's process and is reached
// back across the plugin connection. A host launches it; run by hand, it
// says so and exits.
package main

import (
	"github.com/blairham/cluster-providers/plugin/serve"
	"github.com/blairham/cluster-providers/vcluster"
)

func main() { serve.Provider(vcluster.Driver()) }
