// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package wait_test

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/cluster-providers/kube/wait"
)

const tick = time.Millisecond

// notYet fails a wait the fake will never satisfy, quickly.
func notYet(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	t.Cleanup(cancel)
	return ctx
}

// always returns a done func that reports ok and err every time.
func always(ok bool, err error) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) { return ok, err }
}

func TestPoll(t *testing.T) {
	n := 0
	err := wait.Poll(t.Context(), tick, func(context.Context) (bool, error) {
		n++
		return n == 3, nil
	})
	if err != nil || n != 3 {
		t.Errorf("Poll = %v after %d calls, want nil after 3", err, n)
	}
	boom := errors.New("boom")
	if err = wait.Poll(t.Context(), tick, always(false, boom)); !errors.Is(err, boom) {
		t.Errorf("Poll = %v, want boom", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = wait.Poll(ctx, tick, always(false, nil)); !errors.Is(err, context.Canceled) {
		t.Errorf("Poll = %v, want context.Canceled", err)
	}
	if err = wait.Poll(t.Context(), 0, always(true, nil)); err == nil {
		t.Error("Poll with no interval succeeded")
	}
}

func meta(name string, gen int64) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: "web", Generation: gen}
}

func TestRolloutReady(t *testing.T) {
	two := int32(2)
	for _, tc := range []struct {
		obj   runtime.Object
		kind  string
		name  string
		ready bool
	}{
		{kind: wait.Deployment, name: "d", ready: true, obj: &appsv1.Deployment{
			ObjectMeta: meta("d", 2), Spec: appsv1.DeploymentSpec{Replicas: &two},
			Status: appsv1.DeploymentStatus{ObservedGeneration: 2, UpdatedReplicas: 2, AvailableReplicas: 2},
		}},
		{kind: wait.Deployment, name: "d", obj: &appsv1.Deployment{
			ObjectMeta: meta("d", 3), Spec: appsv1.DeploymentSpec{Replicas: &two},
			Status: appsv1.DeploymentStatus{ObservedGeneration: 2, UpdatedReplicas: 2, AvailableReplicas: 2},
		}},
		{kind: wait.Deployment, name: "d", obj: &appsv1.Deployment{
			ObjectMeta: meta("d", 1),
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 1, AvailableReplicas: 0},
		}},
		{kind: wait.StatefulSet, name: "s", ready: true, obj: &appsv1.StatefulSet{
			ObjectMeta: meta("s", 1), Spec: appsv1.StatefulSetSpec{Replicas: &two},
			Status: appsv1.StatefulSetStatus{ObservedGeneration: 1, UpdatedReplicas: 2, AvailableReplicas: 2},
		}},
		{kind: wait.StatefulSet, name: "s", obj: &appsv1.StatefulSet{
			ObjectMeta: meta("s", 1), Spec: appsv1.StatefulSetSpec{Replicas: &two},
			Status: appsv1.StatefulSetStatus{ObservedGeneration: 1, UpdatedReplicas: 1, AvailableReplicas: 2},
		}},
		{kind: wait.DaemonSet, name: "ds", ready: true, obj: &appsv1.DaemonSet{
			ObjectMeta: meta("ds", 1),
			Status: appsv1.DaemonSetStatus{
				ObservedGeneration: 1, DesiredNumberScheduled: 3, UpdatedNumberScheduled: 3, NumberAvailable: 3,
			},
		}},
		{kind: wait.DaemonSet, name: "ds", obj: &appsv1.DaemonSet{
			ObjectMeta: meta("ds", 1),
			Status: appsv1.DaemonSetStatus{
				ObservedGeneration: 1, DesiredNumberScheduled: 3, UpdatedNumberScheduled: 3, NumberAvailable: 2,
			},
		}},
	} {
		kube := k8sfake.NewClientset(tc.obj)
		ctx := t.Context()
		if !tc.ready {
			ctx = notYet(t)
		}
		err := wait.Rollout(ctx, kube, "web", tc.kind, tc.name, tick)
		if tc.ready && err != nil {
			t.Errorf("%s %+v: %v", tc.kind, tc.obj, err)
		}
		if !tc.ready && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s %+v = %v, want a deadline error", tc.kind, tc.obj, err)
		}
	}
}

func TestRolloutWaitsForTheWorkloadToAppear(t *testing.T) {
	kube := k8sfake.NewClientset()
	calls := 0
	kube.PrependReactor("get", "deployments", func(k8stesting.Action) (bool, runtime.Object, error) {
		calls++
		if calls < 3 {
			return false, nil, nil
		}
		return true, &appsv1.Deployment{
			ObjectMeta: meta("d", 1),
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 1, AvailableReplicas: 1},
		}, nil
	})
	if err := wait.Rollout(t.Context(), kube, "web", wait.Deployment, "d", tick); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Errorf("%d reads, want 3", calls)
	}
}

func TestRolloutRefusesOtherKinds(t *testing.T) {
	err := wait.Rollout(t.Context(), k8sfake.NewClientset(), "web", "Job", "j", tick)
	var uk *wait.UnsupportedKindError
	if !errors.As(err, &uk) || uk.Kind != "Job" {
		t.Errorf("err = %v, want *UnsupportedKindError for Job", err)
	}
}

func TestSettled(t *testing.T) {
	if err := wait.Settled(t.Context(), k8sfake.NewClientset(), "gone", tick); err != nil {
		t.Errorf("missing namespace: %v", err)
	}
	live := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "web"}}
	if err := wait.Settled(t.Context(), k8sfake.NewClientset(live), "web", tick); err != nil {
		t.Errorf("live namespace: %v", err)
	}
	now := metav1.Now()
	dying := k8sfake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "web", DeletionTimestamp: &now, Finalizers: []string{"kubernetes"},
	}})
	if err := wait.Settled(notYet(t), dying, "web", tick); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("deleting namespace = %v, want a deadline error", err)
	}
}

func widget(gen int64, conds ...any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.dev/v1",
		"kind":       "Widget",
		"metadata":   map[string]any{"name": "w", "namespace": "web", "generation": gen},
		"status":     map[string]any{"conditions": conds},
	}}
}

// ready is a Ready condition with the given status and, when gen is not
// zero, observedGeneration.
func ready(status string, gen int64) map[string]any {
	c := map[string]any{"type": "Ready", "status": status}
	if gen != 0 {
		c["observedGeneration"] = gen
	}
	return c
}

func TestCondition(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "example.dev", Version: "v1", Resource: "widgets"}
	lists := map[schema.GroupVersionResource]string{gvr: "WidgetList"}
	for _, tc := range []struct {
		obj  *unstructured.Unstructured
		name string
		ok   bool
	}{
		{name: "true", obj: widget(1, ready("True", 0)), ok: true},
		{name: "false", obj: widget(1, ready("False", 0))},
		{name: "another type", obj: widget(1, map[string]any{"type": "Synced", "status": "True"})},
		{name: "no conditions", obj: widget(1)},
		{name: "current generation", obj: widget(2, ready("True", 2)), ok: true},
		{name: "old generation", obj: widget(2, ready("True", 1))},
	} {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, tc.obj)
		ctx := t.Context()
		if !tc.ok {
			ctx = notYet(t)
		}
		err := wait.Condition(ctx, dyn, gvr, "web", "w", "Ready", tick)
		if tc.ok && err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
		if !tc.ok && !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s = %v, want a deadline error", tc.name, err)
		}
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists)
	err := wait.Condition(notYet(t), dyn, gvr, "web", "w", "Ready", tick)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("missing object = %v, want a deadline error", err)
	}
}
