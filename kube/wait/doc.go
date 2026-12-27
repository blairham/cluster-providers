// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package wait polls a cluster until something is true: a workload rolled
// out, a namespace done deleting, or an object reporting a condition. Every
// wait ends when its context does; none has a timeout of its own.
package wait
