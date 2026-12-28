// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package wait

import (
	"context"
	"errors"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
)

// The workload kinds Rollout knows.
const (
	Deployment  = "Deployment"
	StatefulSet = "StatefulSet"
	DaemonSet   = "DaemonSet"
)

// UnsupportedKindError means Rollout was asked about a kind it cannot judge.
type UnsupportedKindError struct {
	Kind string
}

func (e *UnsupportedKindError) Error() string {
	return fmt.Sprintf("wait: cannot wait for a %s to roll out (want %s, %s or %s)",
		e.Kind, Deployment, StatefulSet, DaemonSet)
}

// Poll calls done at once and then every interval, until it reports true,
// returns an error, or ctx ends.
func Poll(ctx context.Context, interval time.Duration, done func(context.Context) (bool, error)) error {
	if interval <= 0 {
		return errors.New("wait: the interval must be positive")
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		ok, err := done(ctx)
		if err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Rollout waits until the named Deployment, StatefulSet or DaemonSet has
// every replica (for a DaemonSet, every scheduled pod) up to date and
// available, as of its latest generation. A workload not yet created is
// waited for.
func Rollout(
	ctx context.Context,
	kube kubernetes.Interface,
	namespace, kind, name string,
	interval time.Duration,
) error {
	var get func(context.Context) (bool, error)
	apps := kube.AppsV1()
	switch kind {
	case Deployment:
		get = func(ctx context.Context) (bool, error) {
			d, err := apps.Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			return deploymentReady(d), nil
		}
	case StatefulSet:
		get = func(ctx context.Context) (bool, error) {
			s, err := apps.StatefulSets(namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			return statefulSetReady(s), nil
		}
	case DaemonSet:
		get = func(ctx context.Context) (bool, error) {
			d, err := apps.DaemonSets(namespace).Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				return false, err
			}
			return daemonSetReady(d), nil
		}
	default:
		return &UnsupportedKindError{Kind: kind}
	}
	err := Poll(ctx, interval, func(ctx context.Context) (bool, error) {
		ok, err := get(ctx)
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return ok, err
	})
	if err != nil {
		return fmt.Errorf("waiting for %s %s/%s: %w", kind, namespace, name, err)
	}
	return nil
}

// replicas is a workload's wanted replica count, which defaults to one.
func replicas(r *int32) int32 {
	if r == nil {
		return 1
	}
	return *r
}

func deploymentReady(d *appsv1.Deployment) bool {
	want := replicas(d.Spec.Replicas)
	return d.Status.ObservedGeneration >= d.Generation && d.Status.UpdatedReplicas >= want &&
		d.Status.AvailableReplicas >= want
}

func statefulSetReady(s *appsv1.StatefulSet) bool {
	want := replicas(s.Spec.Replicas)
	return s.Status.ObservedGeneration >= s.Generation && s.Status.UpdatedReplicas >= want &&
		s.Status.AvailableReplicas >= want
}

func daemonSetReady(d *appsv1.DaemonSet) bool {
	want := d.Status.DesiredNumberScheduled
	return d.Status.ObservedGeneration >= d.Generation && d.Status.UpdatedNumberScheduled >= want &&
		d.Status.NumberAvailable >= want
}

// Settled waits while the namespace is being deleted, so an apply right
// after a removal does not race the namespace's removal. A missing or live
// namespace returns at once.
func Settled(ctx context.Context, kube kubernetes.Interface, namespace string, interval time.Duration) error {
	return Poll(ctx, interval, func(ctx context.Context) (bool, error) {
		ns, err := kube.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return ns.DeletionTimestamp == nil, nil
	})
}

// Condition waits until the named object reports condType with status
// "True" in status.conditions, for its latest generation when the condition
// records one. An empty namespace names a cluster-scoped object. An object
// not yet created is waited for.
func Condition(
	ctx context.Context,
	dyn dynamic.Interface,
	gvr schema.GroupVersionResource,
	namespace, name, condType string,
	interval time.Duration,
) error {
	var r dynamic.ResourceInterface = dyn.Resource(gvr)
	if namespace != "" {
		r = dyn.Resource(gvr).Namespace(namespace)
	}
	err := Poll(ctx, interval, func(ctx context.Context) (bool, error) {
		u, err := r.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return hasCondition(u, condType)
	})
	if err != nil {
		return fmt.Errorf("waiting for %s %s on %s %s: %w", condType, metav1.ConditionTrue, gvr.Resource, name, err)
	}
	return nil
}

func hasCondition(u *unstructured.Unstructured, condType string) (bool, error) {
	conds, _, err := unstructured.NestedSlice(u.Object, "status", "conditions")
	if err != nil {
		return false, err
	}
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if !ok || m["type"] != condType {
			continue
		}
		if g, ok := m["observedGeneration"].(int64); ok && g < u.GetGeneration() {
			return false, nil
		}
		return m["status"] == string(metav1.ConditionTrue), nil
	}
	return false, nil
}
