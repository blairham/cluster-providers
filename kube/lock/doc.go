// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package lock takes a cross-process exclusive lock on a file, for writers
// of kubeconfig and state files that more than one program may run at once.
//
// On Unix it is flock(2); on Windows it is LockFileEx. The lock belongs to
// the open file, so the operating system releases it when the holder exits,
// and two Lock calls in one process exclude each other as two processes do.
// The lock file itself is left in place: removing it would let a waiter that
// already opened it lock a file nobody else can see.
package lock
