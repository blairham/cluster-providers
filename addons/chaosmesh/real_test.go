// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaosmesh_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/addons/chaosmesh"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/kind"
)

const realEnv = "CLUSTER_PROVIDERS_REAL_ADDONS"

// TestRealChaosMeshOnKind installs Chaos Mesh on a kind cluster, kills a pod
// with a PodChaos, uninstalls it, then checks that a daemon that cannot
// lands on no node ends Install with the cause, not the timeout.
func TestRealChaosMeshOnKind(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("set " + realEnv + "=1 to install the add-on on a real kind cluster")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", filepath.Join(home, "config"))
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Minute)
	defer cancel()

	p, err := kind.New(kind.Options{}, cluster.Settings{Owner: "conformance", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ref := cluster.Ref{Name: "cp-chaosmesh"}
	t.Cleanup(func() {
		if derr := p.Delete(context.WithoutCancel(t.Context()), ref); derr != nil {
			t.Errorf("cleanup: %v", derr)
		}
	})
	if _, err = p.Ensure(ctx, cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	s, err := p.Open(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}

	a := chaosmesh.New(chaosmesh.Options{Owner: "conformance"})
	st, err := a.Install(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Ready || st.Version != chaosmesh.Version() {
		t.Fatalf("status = %+v", st)
	}
	start := time.Now()
	if _, err = a.Install(ctx, s); err != nil {
		t.Fatalf("a second Install: %v", err)
	}
	t.Logf("a second Install took %s", time.Since(start))

	killAPod(ctx, t, kube, dyn)

	if err = a.Uninstall(ctx, s); err != nil {
		t.Fatal(err)
	}
	if st, err = a.Status(ctx, s); err != nil || st.Installed {
		t.Errorf("after Uninstall: %+v, %v", st, err)
	}

	broken := chaosmesh.New(
		chaosmesh.Options{Owner: "conformance", Nodes: []string{"absent-node"}, Timeout: 8 * time.Minute},
	)
	_, err = broken.Install(ctx, s)
	var de *chaosmesh.DaemonError
	if !errors.As(err, &de) || de.Reason != "NoNodes" || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a daemon on no node: %v, want a *DaemonError with reason NoNodes", err)
	} else {
		t.Logf("the cause: %v", de)
	}
	if err = broken.Uninstall(ctx, s); err != nil {
		t.Error(err)
	}
}

// killAPod runs a pod and a PodChaos that kills it, and waits for it to go.
func killAPod(ctx context.Context, t *testing.T, kube kubernetes.Interface, dyn dynamic.Interface) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "victim"}}
	if _, err := kube.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "victim", Namespace: "victim", Labels: map[string]string{"app": "victim"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Name: "pause", Image: "registry.k8s.io/pause:3.10",
		}}},
	}
	if _, err := kube.CoreV1().Pods("victim").Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	chaos := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "chaos-mesh.org/v1alpha1",
		"kind":       "PodChaos",
		"metadata":   map[string]any{"name": "kill", "namespace": "victim"},
		"spec": map[string]any{
			"action": "pod-kill",
			"mode":   "one",
			"selector": map[string]any{
				"namespaces":     []any{"victim"},
				"labelSelectors": map[string]any{"app": "victim"},
			},
		},
	}}
	gvr := schema.GroupVersionResource{Group: "chaos-mesh.org", Version: "v1alpha1", Resource: "podchaos"}
	if _, err := dyn.Resource(gvr).Namespace("victim").Create(ctx, chaos, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Minute)
	for {
		_, err := kube.CoreV1().Pods("victim").Get(ctx, "victim", metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the PodChaos did not kill the pod: %v", err)
		}
		time.Sleep(2 * time.Second)
	}
	_ = dyn.Resource(gvr).Namespace("victim").Delete(ctx, "kill", metav1.DeleteOptions{})
	_ = kube.CoreV1().Namespaces().Delete(ctx, "victim", metav1.DeleteOptions{})
}
