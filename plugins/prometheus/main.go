// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command prometheus is the Prometheus add-on as a plugin, published at
// cluster/addon/prometheus: package prometheus's driver, served with
// plugin/serve. A host launches it; run by hand, it says so and exits.
package main

import (
	"github.com/blairham/cluster-providers/addons/prometheus"
	"github.com/blairham/cluster-providers/plugin/serve"
)

func main() { serve.Addon(prometheus.Driver()) }
