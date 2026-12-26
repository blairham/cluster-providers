// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package addon

import "context"

// Outputter is implemented by an [Addon] that offers values a workload's
// configuration may use, and services it stands in for, such as the address
// of a database it runs. It is optional: a consumer asks for it with a type
// assertion.
//
// Outputs depend on the add-on's own options alone, never on a cluster, so
// a consumer can resolve its configuration before any cluster exists.
type Outputter interface {
	Outputs(ctx context.Context) (*Outputs, error)
}

// Outputs are what an add-on offers.
type Outputs struct {
	// Values are named values, such as an endpoint's host. Every name
	// starts with Prefix.
	Values map[string]string
	// Services are the services it stands in for, by name, such as
	// "rds/orders".
	Services map[string]Service
	// Prefix is the add-on's own: a consumer may refuse a reference that
	// starts with it but names no value, instead of reading it as empty.
	Prefix string
}

// Service is one service an add-on stands in for.
type Service struct {
	// Capabilities are what it can be used as, such as "postgres", each
	// with the outputs and secrets that use needs.
	Capabilities map[string]Capability
	// Outputs are its values, such as "host" and "port".
	Outputs map[string]string
	// Secrets are references to its secrets, such as a password; never a
	// value.
	Secrets map[string]SecretRef
}

// Capability is one use of a [Service], and the names of the outputs and
// secrets that use needs.
type Capability struct {
	Outputs []string
	Secrets []string
}

// SecretRef names keys of a Secret.
type SecretRef struct {
	Namespace, Name string
	Keys            []string
}
