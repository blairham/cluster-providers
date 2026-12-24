// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package slot_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/cluster-providers/slot"
)

// casClient is a fake clientset that, like an API server, refuses an update
// or a delete whose resourceVersion is stale. The stock fake ignores it.
func casClient(t *testing.T) *fake.Clientset {
	t.Helper()
	c := fake.NewClientset()
	var mu sync.Mutex
	gvr := coordinationv1.SchemeGroupVersion.WithResource("leases")
	current := func(ns, name string) (*coordinationv1.Lease, error) {
		obj, err := c.Tracker().Get(gvr, ns, name)
		if err != nil {
			return nil, err
		}
		l, _ := obj.(*coordinationv1.Lease)
		return l, nil
	}
	// Each write is checked and applied under one lock, as one step, and
	// gets a fresh resourceVersion (the tracker leaves it empty).
	var rv int
	next := func() string { rv++; return strconv.Itoa(rv) }
	conflict := func(name string) error {
		return apierrors.NewConflict(gvr.GroupResource(), name, errors.New("stale resourceVersion"))
	}
	c.PrependReactor("create", "leases", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		l, _ := a.(k8stesting.CreateAction).GetObject().(*coordinationv1.Lease)
		l = l.DeepCopy()
		l.ResourceVersion = next()
		if err := c.Tracker().Create(gvr, l, a.GetNamespace()); err != nil {
			return true, nil, err
		}
		return true, l, nil
	})
	c.PrependReactor("update", "leases", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		l, _ := a.(k8stesting.UpdateAction).GetObject().(*coordinationv1.Lease)
		cur, err := current(a.GetNamespace(), l.Name)
		if err != nil {
			return true, nil, err
		}
		if cur.ResourceVersion != l.ResourceVersion {
			return true, nil, conflict(l.Name)
		}
		l = l.DeepCopy()
		l.ResourceVersion = next()
		if err := c.Tracker().Update(gvr, l, a.GetNamespace()); err != nil {
			return true, nil, err
		}
		return true, l, nil
	})
	c.PrependReactor("delete", "leases", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		d, _ := a.(k8stesting.DeleteAction)
		cur, err := current(d.GetNamespace(), d.GetName())
		if err != nil {
			return true, nil, err
		}
		if pre := d.GetDeleteOptions().Preconditions; pre != nil && pre.ResourceVersion != nil &&
			*pre.ResourceVersion != cur.ResourceVersion {
			return true, nil, conflict(d.GetName())
		}
		return true, nil, c.Tracker().Delete(gvr, d.GetNamespace(), d.GetName())
	})
	return c
}

type clock struct {
	now time.Time
	mu  sync.Mutex
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func pool(clk *clock, holder string) slot.Pool {
	return slot.Pool{Clock: clk.Now, Namespace: "slots", Name: "addr", Holder: holder, Size: 2, Duration: time.Minute}
}

func TestTheFakeRefusesAStaleWrite(t *testing.T) {
	c := casClient(t)
	leases := c.CoordinationV1().Leases("slots")
	l, err := leases.Create(
		t.Context(),
		&coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "x"}},
		metav1.CreateOptions{},
	)
	if err != nil {
		t.Fatal(err)
	}
	stale := l.DeepCopy()
	if _, err = leases.Update(t.Context(), l, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err = leases.Update(t.Context(), stale, metav1.UpdateOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("a stale update = %v, want a conflict: the instrument cannot see a lost race", err)
	}
}

func TestClaimTakesTheLowestFreeAndThenFills(t *testing.T) {
	c, clk := casClient(t), &clock{now: time.Unix(1000, 0)}
	a, err := pool(clk, "a").Claim(t.Context(), c)
	if err != nil || a.Slot != 0 {
		t.Fatalf("a = %+v, %v; want slot 0", a, err)
	}
	b, err := pool(clk, "b").Claim(t.Context(), c)
	if err != nil || b.Slot != 1 {
		t.Fatalf("b = %+v, %v; want slot 1", b, err)
	}
	if _, cerr := pool(clk, "c").Claim(t.Context(), c); !errors.Is(cerr, slot.ErrFull) {
		t.Errorf("a third claimant: %v, want ErrFull", cerr)
	}
	again, err := pool(clk, "b").Claim(t.Context(), c)
	if err != nil || again.Slot != 1 {
		t.Errorf("b again = %+v, %v; want its own slot 1", again, err)
	}
}

func TestAnExpiredClaimIsTakenOverAndItsHolderLosesIt(t *testing.T) {
	c, clk := casClient(t), &clock{now: time.Unix(1000, 0)}
	p := pool(clk, "a")
	p.Size = 1
	a, err := p.Claim(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	q := pool(clk, "b")
	q.Size = 1
	if _, err = q.Claim(t.Context(), c); !errors.Is(err, slot.ErrFull) {
		t.Fatalf("before expiry: %v, want ErrFull", err)
	}
	clk.advance(30 * time.Second)
	if err = a.Renew(t.Context()); err != nil {
		t.Fatal(err)
	}
	clk.advance(59 * time.Second)
	if _, err = q.Claim(t.Context(), c); !errors.Is(err, slot.ErrFull) {
		t.Fatalf("renewal did not extend the claim: %v", err)
	}
	clk.advance(2 * time.Second)
	b, err := q.Claim(t.Context(), c)
	if err != nil || b.Slot != 0 {
		t.Fatalf("after expiry b = %+v, %v; want slot 0", b, err)
	}
	if err = a.Renew(t.Context()); !errors.Is(err, slot.ErrLost) {
		t.Errorf("the old holder's Renew = %v, want ErrLost", err)
	}
	if err = a.Release(t.Context()); err != nil {
		t.Errorf("releasing a lost slot: %v, want nil", err)
	}
	if _, err = c.CoordinationV1().Leases("slots").Get(t.Context(), "addr-0", metav1.GetOptions{}); err != nil {
		t.Errorf("the old holder's Release removed the new holder's Lease: %v", err)
	}
}

func TestOnlyOneOfManyRacersWinsAnExpiredSlot(t *testing.T) {
	c, clk := casClient(t), &clock{now: time.Unix(1000, 0)}
	p := pool(clk, "old")
	p.Size = 1
	if _, err := p.Claim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	clk.advance(2 * time.Minute)
	var wg sync.WaitGroup
	wins := make(chan string, 8)
	for _, h := range []string{"r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8"} {
		wg.Go(func() {
			q := pool(clk, h)
			q.Size = 1
			if _, err := q.Claim(context.Background(), c); err == nil {
				wins <- h
			} else if !errors.Is(err, slot.ErrFull) {
				t.Errorf("%s: %v", h, err)
			}
		})
	}
	wg.Wait()
	close(wins)
	var winners []string
	for h := range wins {
		winners = append(winners, h)
	}
	if len(winners) != 1 {
		t.Errorf("winners %v, want exactly one", winners)
	}
}

func TestReleaseFreesTheSlot(t *testing.T) {
	c, clk := casClient(t), &clock{now: time.Unix(1000, 0)}
	a, err := pool(clk, "a").Claim(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, err := pool(clk, "b").Claim(t.Context(), c)
	if err != nil || b.Slot != 0 {
		t.Errorf("after release b = %+v, %v; want slot 0", b, err)
	}
}

func TestPoolIsChecked(t *testing.T) {
	c := casClient(t)
	for _, p := range []slot.Pool{
		{Name: "a", Holder: "h", Size: 1, Duration: time.Minute},
		{Namespace: "n", Holder: "h", Size: 1, Duration: time.Minute},
		{Namespace: "n", Name: "a", Size: 1, Duration: time.Minute},
		{Namespace: "n", Name: "a", Holder: "h", Duration: time.Minute},
		{Namespace: "n", Name: "a", Holder: "h", Size: 1},
	} {
		if _, err := p.Claim(t.Context(), c); !errors.Is(err, slot.ErrInvalid) {
			t.Errorf("Claim(%+v) = %v, want ErrInvalid", p, err)
		}
	}
	if acts := c.Actions(); len(acts) != 0 {
		t.Errorf("an invalid pool made %d API calls", len(acts))
	}
}

func TestLosingTheRaceForAnExpiredSlotIsFull(t *testing.T) {
	c, clk := casClient(t), &clock{now: time.Unix(1000, 0)}
	p := pool(clk, "old")
	p.Size = 1
	if _, err := p.Claim(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	clk.advance(2 * time.Minute)
	// A rival takes the slot between this claimant's read and its write.
	var once sync.Once
	gvr := coordinationv1.SchemeGroupVersion.WithResource("leases")
	c.PrependReactor("update", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
		once.Do(func() {
			obj, _ := c.Tracker().Get(gvr, "slots", "addr-0")
			l, _ := obj.(*coordinationv1.Lease)
			l = l.DeepCopy()
			now := metav1.NewMicroTime(clk.Now())
			l.Spec.HolderIdentity, l.Spec.RenewTime, l.ResourceVersion = new("rival"), &now, "rival"
			if err := c.Tracker().Update(gvr, l, "slots"); err != nil {
				t.Error(err)
			}
		})
		return false, nil, nil
	})
	q := pool(clk, "late")
	q.Size = 1
	if cl, err := q.Claim(t.Context(), c); !errors.Is(err, slot.ErrFull) {
		t.Errorf("after losing the race: %+v, %v; want ErrFull", cl, err)
	}
}
