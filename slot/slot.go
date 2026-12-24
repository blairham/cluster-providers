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
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// Error is a constant error, so sentinels are immutable values.
type Error string

func (e Error) Error() string { return string(e) }

const (
	// ErrFull means every slot is held by someone else.
	ErrFull Error = "slot: every slot is held"
	// ErrLost means a claim expired and was taken over, or its Lease was
	// removed: the slot is no longer held.
	ErrLost Error = "slot: the claim is no longer held"
	// ErrInvalid means the pool is not usable as given.
	ErrInvalid Error = "slot: invalid pool"
)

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
	// Duration is how long a claim lasts without renewal. It is stored in
	// whole seconds, rounded up.
	Duration time.Duration
}

func (p Pool) validate() error {
	var problems []string
	if p.Namespace == "" {
		problems = append(problems, "no namespace")
	}
	if p.Name == "" {
		problems = append(problems, "no name")
	}
	if p.Holder == "" {
		problems = append(problems, "no holder")
	}
	if p.Size <= 0 {
		problems = append(problems, fmt.Sprintf("size %d is not positive", p.Size))
	}
	if p.Duration <= 0 || p.Duration > math.MaxInt32*time.Second {
		problems = append(
			problems,
			fmt.Sprintf("duration %s is not between a second and %d seconds", p.Duration, math.MaxInt32),
		)
	}
	if problems != nil {
		return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(problems, "; "))
	}
	return nil
}

func (p Pool) now() time.Time {
	if p.Clock != nil {
		return p.Clock()
	}
	return time.Now()
}

func (p Pool) lease(i int) string { return p.Name + "-" + strconv.Itoa(i) }

func (p Pool) seconds() int32 {
	return int32(
		(p.Duration + time.Second - 1) / time.Second,
	) //nolint:gosec // validate bounds Duration to MaxInt32 seconds.
}

// held reports whether l is held by someone at now.
func held(l *coordinationv1.Lease, now time.Time) bool {
	if l.Spec.HolderIdentity == nil || *l.Spec.HolderIdentity == "" {
		return false
	}
	if l.Spec.RenewTime == nil || l.Spec.LeaseDurationSeconds == nil {
		return true // no expiry recorded: never treat it as abandoned
	}
	return now.Before(l.Spec.RenewTime.Add(time.Duration(*l.Spec.LeaseDurationSeconds) * time.Second))
}

func holder(l *coordinationv1.Lease) string {
	if l.Spec.HolderIdentity == nil {
		return ""
	}
	return *l.Spec.HolderIdentity
}

// Claim takes the lowest free slot, or the claimant's own when it already
// holds one. A pool with every slot held returns an error matching
// [ErrFull].
func (p Pool) Claim(ctx context.Context, c kubernetes.Interface) (*Claim, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	leases := c.CoordinationV1().Leases(p.Namespace)
	found := make([]*coordinationv1.Lease, p.Size)
	for i := range p.Size {
		l, err := leases.Get(ctx, p.lease(i), metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
			continue
		case err != nil:
			return nil, fmt.Errorf("slot: reading %s/%s: %w", p.Namespace, p.lease(i), err)
		}
		if holder(l) == p.Holder {
			cl := &Claim{Slot: i, pool: p, client: c}
			if err := cl.Renew(ctx); err != nil {
				return nil, err
			}
			return cl, nil
		}
		found[i] = l
	}
	for i, l := range found {
		cl, err := p.take(ctx, c, i, l)
		if err != nil {
			return nil, err
		}
		if cl != nil {
			return cl, nil
		}
	}
	return nil, fmt.Errorf("%w: %d slots in %s/%s", ErrFull, p.Size, p.Namespace, p.Name)
}

// take claims slot i, whose Lease was l (nil when there was none). It
// returns nil, nil when someone else holds the slot or won it first.
func (p Pool) take(ctx context.Context, c kubernetes.Interface, i int, l *coordinationv1.Lease) (*Claim, error) {
	now := metav1.NewMicroTime(p.now())
	if l != nil && held(l, now.Time) {
		return nil, nil //nolint:nilnil // a held slot is not an error: the caller tries the next one.
	}
	leases := c.CoordinationV1().Leases(p.Namespace)
	spec := coordinationv1.LeaseSpec{
		HolderIdentity:       &p.Holder,
		LeaseDurationSeconds: new(p.seconds()),
		AcquireTime:          &now,
		RenewTime:            &now,
	}
	var err error
	if l == nil {
		_, err = leases.Create(ctx, &coordinationv1.Lease{
			ObjectMeta: metav1.ObjectMeta{Name: p.lease(i), Namespace: p.Namespace},
			Spec:       spec,
		}, metav1.CreateOptions{})
	} else {
		l = l.DeepCopy()
		l.Spec = spec
		_, err = leases.Update(ctx, l, metav1.UpdateOptions{})
	}
	switch {
	case apierrors.IsAlreadyExists(err), apierrors.IsConflict(err):
		return nil, nil //nolint:nilnil // another claimant won this slot first.
	case err != nil:
		return nil, fmt.Errorf("slot: claiming %s/%s: %w", p.Namespace, p.lease(i), err)
	}
	return &Claim{Slot: i, pool: p, client: c}, nil
}

// Claim is a held slot.
type Claim struct {
	client kubernetes.Interface
	pool   Pool
	// Slot is the slot's number.
	Slot int
}

// get reads the claim's Lease; nil when it is gone or no longer ours.
func (c *Claim) get(ctx context.Context) (*coordinationv1.Lease, error) {
	l, err := c.client.CoordinationV1().Leases(c.pool.Namespace).Get(ctx, c.pool.lease(c.Slot), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil //nolint:nilnil // a missing Lease is reported by the callers.
	}
	if err != nil {
		return nil, fmt.Errorf("slot: reading %s/%s: %w", c.pool.Namespace, c.pool.lease(c.Slot), err)
	}
	if holder(l) != c.pool.Holder {
		return nil, nil //nolint:nilnil // someone else's Lease is reported by the callers.
	}
	return l, nil
}

// tries bounds the retries after a concurrent write to the claim's Lease.
const tries = 5

// Renew extends the claim by the pool's Duration. A claim taken over after
// it expired returns an error matching [ErrLost]; the slot is no longer
// held.
func (c *Claim) Renew(ctx context.Context) error {
	for range tries {
		l, err := c.get(ctx)
		if err != nil {
			return err
		}
		if l == nil {
			return fmt.Errorf("%w: slot %d of %s/%s", ErrLost, c.Slot, c.pool.Namespace, c.pool.Name)
		}
		now := metav1.NewMicroTime(c.pool.now())
		l.Spec.RenewTime = &now
		l.Spec.LeaseDurationSeconds = new(c.pool.seconds())
		_, err = c.client.CoordinationV1().Leases(c.pool.Namespace).Update(ctx, l, metav1.UpdateOptions{})
		if apierrors.IsConflict(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("slot: renewing %s/%s: %w", c.pool.Namespace, c.pool.lease(c.Slot), err)
		}
		return nil
	}
	return fmt.Errorf("slot: renewing %s/%s: it kept changing underneath", c.pool.Namespace, c.pool.lease(c.Slot))
}

// Release gives the slot up. Releasing a slot no longer held is not an
// error.
func (c *Claim) Release(ctx context.Context) error {
	for range tries {
		l, err := c.get(ctx)
		if err != nil || l == nil {
			return err
		}
		err = c.client.CoordinationV1().Leases(c.pool.Namespace).Delete(ctx, l.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &l.UID, ResourceVersion: &l.ResourceVersion},
		})
		switch {
		case apierrors.IsConflict(err):
			continue
		case apierrors.IsNotFound(err):
			return nil
		case err != nil:
			return fmt.Errorf("slot: releasing %s/%s: %w", c.pool.Namespace, l.Name, err)
		}
		return nil
	}
	return fmt.Errorf("slot: releasing %s/%s: it kept changing underneath", c.pool.Namespace, c.pool.lease(c.Slot))
}
