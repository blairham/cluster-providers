// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package prometheus is an add-on: one pinned Prometheus server, in memory,
// that scrapes every kubelet's cAdvisor metrics, so container CPU and memory
// can be read for any workload on the cluster.
//
// On a layered cluster the server runs on the host, where the kubelets are,
// and a relay inside the layered cluster reaches it, so the endpoint is the
// same on every provider.
package prometheus

import (
	"time"

	"github.com/blairham/cluster-providers/addon"
)

// Options configure the add-on.
type Options struct {
	// Owner marks what the add-on creates ([cluster.OwnerLabel]).
	// Required.
	Owner string
	// ScrapeInterval is how often the kubelets are scraped. Zero means
	// five seconds.
	ScrapeInterval time.Duration
}

// New returns the add-on.
func New(_ Options) addon.Addon { return nil }
