// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command k3s is the k3s provider as a plugin, published at
// cluster/provider/k3s: package k3s's driver, served with plugin/serve. A
// host launches it; run by hand, it says so and exits.
package main

import (
	"github.com/blairham/cluster-providers/k3s"
	"github.com/blairham/cluster-providers/plugin/serve"
)

func main() { serve.Provider(k3s.Driver()) }
