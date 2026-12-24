// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply_test

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/cluster-providers/internal/apply"
)

func client(t *testing.T, objs ...runtime.Object) *apply.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	return &apply.Client{Dyn: dynamicfake.NewSimpleDynamicClient(scheme, objs...), Mapper: mapper}
}

func cm(name string, labels map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: labels},
	}
}

func TestRemoveTakesOnlyWhatCarriesTheLabels(t *testing.T) {
	mine := apply.Labels("me", "tool")
	c := client(t, cm("mine", mine), cm("theirs", apply.Labels("them", "tool")), cm("unlabeled", nil))
	objs, err := apply.Objects(cm("mine", nil), cm("theirs", nil), cm("unlabeled", nil), cm("missing", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Remove(t.Context(), objs, mine); err != nil {
		t.Fatal(err)
	}
	r := c.Dyn.Resource(schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}).Namespace("ns")
	if _, err = r.Get(t.Context(), "mine", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("mine survived: %v", err)
	}
	for _, n := range []string{"theirs", "unlabeled"} {
		if _, err = r.Get(t.Context(), n, metav1.GetOptions{}); err != nil {
			t.Errorf("%s was removed: %v", n, err)
		}
	}
}

func TestObjectsDropsServerFields(t *testing.T) {
	objs, err := apply.Objects(cm("x", nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := objs[0].Object["status"]; ok {
		t.Error("status kept")
	}
	if objs[0].GetKind() != "ConfigMap" || objs[0].GetNamespace() != "ns" {
		t.Errorf("object = %v", objs[0].Object)
	}
}

func TestCarries(t *testing.T) {
	if !apply.Carries(map[string]string{"a": "1", "b": "2"}, map[string]string{"a": "1"}) {
		t.Error("a superset does not carry")
	}
	if apply.Carries(map[string]string{"a": "2"}, map[string]string{"a": "1"}) {
		t.Error("a different value carries")
	}
}

func TestNamespaceIsTakenOnlyWhenOwnedOrMissing(t *testing.T) {
	labels := apply.Labels("me", "web")
	ns := func(name string, l map[string]string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: l}}
	}
	kube := k8sfake.NewClientset(ns("theirs", nil), ns("mine", labels))
	for name, want := range map[string]int{"theirs": 0, "mine": 1, "missing": 1} {
		objs, err := apply.Namespace(t.Context(), kube, name, labels)
		if err != nil || len(objs) != want {
			t.Errorf("%s: %d objects, %v; want %d", name, len(objs), err, want)
		}
	}
}

func TestSettledWaitsForATerminatingNamespace(t *testing.T) {
	gone := metav1.Now()
	kube := k8sfake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "live"}},
		&corev1.Namespace{
			ObjectMeta: metav1.ObjectMeta{Name: "leaving", DeletionTimestamp: &gone, Finalizers: []string{"kubernetes"}},
		},
	)
	for _, name := range []string{"live", "missing"} {
		if err := apply.Settled(t.Context(), kube, name, time.Millisecond); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := apply.Settled(ctx, kube, "leaving", time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a terminating namespace: %v, want the wait to run out", err)
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		_ = kube.CoreV1().Namespaces().Delete(context.Background(), "leaving", metav1.DeleteOptions{})
	}()
	if err := apply.Settled(t.Context(), kube, "leaving", time.Millisecond); err != nil {
		t.Errorf("once it is gone: %v", err)
	}
}
