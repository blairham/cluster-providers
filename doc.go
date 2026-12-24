// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package clusterproviders is one contract for making, finding and
// connecting to Kubernetes clusters. Providers register in-process and are
// chosen at run time by name.
//
// The module is v0: breaking changes are allowed until kind and at least one
// other provider pass its conformance suite.
package clusterproviders
