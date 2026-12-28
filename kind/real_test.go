// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kind_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/kind"
)

// realEnv turns on the tests that make a real kind cluster. They need a
// container runtime and minutes, so they run in CI's kind job, not in
// `make test`.
const realEnv = "CLUSTER_PROVIDERS_REAL_KIND"

// TestRealCluster creates, opens and deletes a real kind cluster, and checks
// that neither the caller's kubeconfig nor anything outside the state
// directory is touched.
func TestRealCluster(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("set " + realEnv + "=1 to make a real kind cluster")
	}
	home := t.TempDir()
	userKC := filepath.Join(home, ".kube", "config")
	if err := os.MkdirAll(filepath.Dir(userKC), 0o700); err != nil {
		t.Fatal(err)
	}
	orig := []byte("apiVersion: v1\nkind: Config\ncurrent-context: mine\n")
	if err := os.WriteFile(userKC, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", userKC)

	// A host directory every node mounts, with a file in it to find there.
	shared := t.TempDir()
	if err := os.WriteFile(filepath.Join(shared, "probe"), []byte("mounted"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := kind.New(
		kind.Options{Mounts: []kind.Mount{{HostPath: shared}}},
		cluster.Settings{Owner: "conformance", StateDir: t.TempDir()},
	)
	if err != nil {
		t.Fatal(err)
	}
	ref := cluster.Ref{Name: "cp-real"}
	t.Cleanup(func() {
		// t.Context is canceled before cleanups run.
		if xerr := p.Delete(context.WithoutCancel(t.Context()), ref); xerr != nil {
			t.Errorf("cleanup: %v", xerr)
		}
	})

	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != "conformance" || info.ID == "" {
		t.Errorf("info = %+v", info)
	}

	sess, err := p.Open(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := cluster.RESTConfig(t.Context(), sess)
	if err != nil {
		t.Fatal(err)
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, xerr := c.Discovery().ServerVersion(); xerr != nil {
		t.Errorf("reaching the cluster: %v", xerr)
	}
	// The session names the node containers, and each mounts the directory.
	na, ok := sess.(cluster.NodeAccess)
	if !ok {
		t.Fatal("a kind session offers no NodeAccess")
	}
	n, err := na.Nodes(t.Context())
	if err != nil || len(n.Names) == 0 {
		t.Fatalf("Nodes = %+v, %v", n, err)
	}
	for _, node := range n.Names {
		out, xerr := exec.CommandContext(t.Context(), n.Runtime, "exec", node, "cat", filepath.Join(shared, "probe")).Output()
		if xerr != nil || string(out) != "mounted" {
			t.Errorf("node %s reads %q, %v from the mounted directory", node, out, xerr)
		}
	}
	if xerr := sess.Close(); xerr != nil {
		t.Error(xerr)
	}

	if xerr := p.Delete(t.Context(), ref); xerr != nil {
		t.Fatal(xerr)
	}
	if _, xerr := p.Lookup(t.Context(), ref); !errors.Is(xerr, cluster.ErrNotFound) {
		t.Errorf("after Delete, Lookup = %v, want ErrNotFound", xerr)
	}
	got, err := os.ReadFile(userKC)
	if err != nil || !bytes.Equal(got, orig) {
		t.Errorf("the caller's kubeconfig changed: %q, %v", got, err)
	}
}

// TestRealRegistry creates a kind cluster with a local registry, pushes an
// image to it from this machine, runs a pod from it, and checks that Delete
// leaves no registry container behind.
func TestRealRegistry(t *testing.T) {
	if os.Getenv(realEnv) == "" {
		t.Skip("set " + realEnv + "=1 to make a real kind cluster")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", filepath.Join(home, ".kube", "config"))

	p, err := kind.New(kind.Options{Registry: true}, cluster.Settings{Owner: "conformance", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ref := cluster.Ref{Name: "cp-real-registry"}
	registry := ref.Name + "-registry"
	t.Cleanup(func() {
		if xerr := p.Delete(context.WithoutCancel(t.Context()), ref); xerr != nil {
			t.Errorf("cleanup: %v", xerr)
		}
	})
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil {
		t.Fatal(err)
	}
	r := info.Capabilities.Registry
	if r == nil || !strings.HasPrefix(r.Push, "localhost:") || r.Pull != r.Push {
		t.Fatalf("Capabilities.Registry = %+v", r)
	}

	// Ensure again reuses the registry and its port.
	again, err := p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil || again.Created || again.Capabilities.Registry == nil || *again.Capabilities.Registry != *r {
		t.Fatalf("second Ensure = %+v, %v", again, err)
	}

	image := r.Push + "/busybox:1.37"
	docker := func(args ...string) {
		t.Helper()
		if out, xerr := exec.CommandContext(t.Context(), "docker", args...).CombinedOutput(); xerr != nil {
			t.Fatalf("docker %v: %v\n%s", args, xerr, out)
		}
	}
	docker("pull", "busybox:1.37")
	docker("tag", "busybox:1.37", image)
	t.Cleanup(func() { _ = exec.Command("docker", "rmi", image).Run() })
	docker("push", image)

	sess, err := p.Open(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sess.Close() }()
	cfg, err := cluster.RESTConfig(t.Context(), sess)
	if err != nil {
		t.Fatal(err)
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cm, err := c.CoreV1().ConfigMaps("kube-public").Get(t.Context(), "local-registry-hosting", metav1.GetOptions{})
	if err != nil || !strings.Contains(cm.Data["localRegistryHosting.v1"], "host: "+r.Push) {
		t.Fatalf("local-registry-hosting = %+v, %v", cm, err)
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "from-registry", Namespace: "default"},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers:    []corev1.Container{{Name: "probe", Image: image, Command: []string{"true"}}},
		},
	}
	// The default ServiceAccount may lag the cluster's readiness.
	if xerr := wait.PollUntilContextTimeout(
		t.Context(),
		time.Second,
		time.Minute,
		true,
		func(ctx context.Context) (bool, error) {
			_, cerr := c.CoreV1().Pods("default").Create(ctx, pod, metav1.CreateOptions{})
			return cerr == nil, nil
		},
	); xerr != nil {
		t.Fatalf("creating the pod: %v", xerr)
	}
	var phase corev1.PodPhase
	if xerr := wait.PollUntilContextTimeout(
		t.Context(),
		2*time.Second,
		3*time.Minute,
		true,
		func(ctx context.Context) (bool, error) {
			got, gerr := c.CoreV1().Pods("default").Get(ctx, pod.Name, metav1.GetOptions{})
			// A failed read is tried again until the timeout.
			if gerr == nil {
				phase = got.Status.Phase
			}
			return phase == corev1.PodSucceeded || phase == corev1.PodFailed, nil
		},
	); xerr != nil ||
		phase != corev1.PodSucceeded {
		t.Fatalf("the pod from %s ended %q, %v", image, phase, xerr)
	}

	if xerr := p.Delete(t.Context(), ref); xerr != nil {
		t.Fatal(xerr)
	}
	out, err := exec.CommandContext(t.Context(), "docker", "ps", "-a", "--format", "{{.Names}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(strings.Fields(string(out)), registry) {
		t.Errorf("the registry container %s outlived the cluster", registry)
	}
}
