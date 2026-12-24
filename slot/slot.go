// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package slot claims one of a fixed number of numbered slots on a cluster,
// with one coordination.k8s.io Lease per slot. Whoever holds a slot's Lease
// owns the slot until it releases it or stops renewing it; a Lease left to
// expire may be taken over. A takeover is a compare-and-swap on the Lease's
// resourceVersion, so two claimants never both win.
//
// It is how a virtual cluster gets one of a pool's pre-made addresses, and
// it is public so a tool can bring its own pool of anything.
package slot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/client-go/kubernetes"
)

// Error is a constant error, so sentinels are immutable values.
type Error string

func (e Error) Error() string { return string(e) }

// ErrFull means every slot is held by someone else.
const ErrFull Error = "slot: every slot is held"

// Pool is a set of slots numbered 0 to Size-1.
type Pool struct {
	// Clock returns the current time. Nil means time.Now.
	Clock func() time.Time
	// Namespace holds the Leases, named "<Name>-<slot>". It must exist:
	// claiming never creates a namespace.
	Namespace, Name string
	// Holder identifies the claimant, such as "dev-web". The library never
	// derives one from the host name or the process.
	Holder string
	// Size is the number of slots.
	Size int
	// Duration is how long a claim lasts without renewal.
	Duration time.Duration
}

// Claim takes the lowest free slot, or the claimant's own when it already
// holds one. A pool with every slot held returns an error matching
// [ErrFull].
func (p Pool) Claim(_ context.Context, _ kubernetes.Interface) (*Claim, error) {
	return nil, fmt.Errorf("slot: Claim: %w", errors.ErrUnsupported)
}

// Claim is a held slot.
type Claim struct {
	// Slot is the slot's number.
	Slot int
}

// Renew extends the claim by the pool's Duration. A claim taken over after
// it expired returns an error; the slot is no longer held.
func (c *Claim) Renew(_ context.Context) error {
	return fmt.Errorf("slot: Renew: %w", errors.ErrUnsupported)
}

// Release gives the slot up. Releasing a slot no longer held is not an
// error.
func (c *Claim) Release(_ context.Context) error {
	return fmt.Errorf("slot: Release: %w", errors.ErrUnsupported)
}
