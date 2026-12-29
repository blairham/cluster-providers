// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster

import (
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/watch"
	k8stesting "k8s.io/client-go/testing"

	"github.com/blairham/cluster-providers/cluster"
)

// watched makes the world's namespace watches one fake watcher, and closes
// opened when the first is opened.
func watched(w *world) (*watch.FakeWatcher, <-chan struct{}) {
	fw := watch.NewFake()
	opened := make(chan struct{})
	var once sync.Once
	w.kube.PrependWatchReactor("namespaces", func(k8stesting.Action) (bool, watch.Interface, error) {
		once.Do(func() { close(opened) })
		return true, fw, nil
	})
	return fw, opened
}

// gone removes the namespace from the fake and sends its Deleted event, as
// the server does once its finalizers have run.
func gone(t *testing.T, w *world, fw *watch.FakeWatcher, ns *corev1.Namespace) {
	t.Helper()
	if err := w.kube.Tracker().Delete(corev1.SchemeGroupVersion.WithResource("namespaces"), "", ns.Name); err != nil {
		t.Fatal(err)
	}
	fw.Delete(ns)
}

// An Ensure that finds the cluster's namespace still being deleted waits
// for it to go, then creates a new cluster rather than taking the dying one.
func TestEnsureWaitsOutANamespaceBeingDeleted(t *testing.T) {
	w := setup(t, "me")
	ref := cluster.Ref{Name: "dev"}
	now := metav1.Now()
	dying := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: w.p.instance(ref).Namespace, Labels: w.p.labels(w.p.instance(ref)),
		DeletionTimestamp: &now, Finalizers: []string{"kubernetes"},
	}}
	if err := w.kube.Tracker().Add(dying); err != nil {
		t.Fatal(err)
	}
	fw, opened := watched(w)
	type result struct {
		info *cluster.Info
		err  error
	}
	done := make(chan result, 1)
	go func() {
		info, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref})
		done <- result{info, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("Ensure returned without waiting for the namespace being deleted: %+v, %v", r.info, r.err)
	case <-opened:
	}
	gone(t, w, fw, dying)
	r := <-done
	if r.err != nil || !r.info.Created {
		t.Fatalf("after the namespace went: %+v, %v; want a cluster this Ensure created", r.info, r.err)
	}
}

// Delete returns only once the namespace is gone, so an Ensure right after
// never finds it terminating.
func TestDeleteWaitsForTheNamespaceToGo(t *testing.T) {
	w := setup(t, "me")
	ref := cluster.Ref{Name: "dev"}
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	// The server keeps a namespace, marked for deletion, while its
	// finalizers run.
	name := w.p.instance(ref).Namespace
	w.kube.PrependReactor("delete", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		ns, err := w.kube.Tracker().Get(corev1.SchemeGroupVersion.WithResource("namespaces"), "", name)
		if err != nil {
			return true, nil, err
		}
		live, ok := ns.(*corev1.Namespace)
		if !ok {
			return true, nil, nil
		}
		marked := live.DeepCopy()
		now := metav1.Now()
		marked.DeletionTimestamp = &now
		return true, nil, w.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("namespaces"), marked, "")
	})
	fw, opened := watched(w)
	done := make(chan error, 1)
	go func() { done <- w.p.Delete(t.Context(), ref) }()
	select {
	case err := <-done:
		t.Fatalf("Delete returned while the namespace was still being deleted: %v", err)
	case <-opened:
	}
	ns, err := w.kube.CoreV1().Namespaces().Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	gone(t, w, fw, ns)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
