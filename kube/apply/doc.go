// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package apply puts objects on a cluster and takes them away again: every
// object is server-side applied, forced, under the caller's field manager
// and with the caller's labels, and removed only while its live copy still
// carries them. Ownership is by label, so Remove never deletes what another
// owner applied.
package apply
