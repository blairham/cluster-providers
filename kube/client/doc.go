// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package client makes a REST config from kubeconfig bytes, with the rules
// every caller of this module shares: TLS is always verified, and server
// warnings are dropped rather than written to the process's stderr.
//
// The one departure from "never touch the process" is a credential plugin:
// a kubeconfig whose user runs one is accepted, and client-go runs it with
// the embedding program's environment plus the entry's own env. Refusing
// such kubeconfigs would refuse most hosted clusters.
package client
