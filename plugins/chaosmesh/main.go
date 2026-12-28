// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command chaosmesh is the Chaos Mesh add-on as a plugin, published at
// cluster/addon/chaosmesh: package chaosmesh's driver, served with
// plugin/serve. A host launches it; run by hand, it says so and exits.
package main

import (
	"github.com/blairham/cluster-providers/addons/chaosmesh"
	"github.com/blairham/cluster-providers/plugin/serve"
)

func main() { serve.Addon(chaosmesh.Driver()) }
