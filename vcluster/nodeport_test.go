// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/cluster-providers/cluster"
)

// nodePortWorld is a world whose exposure is the node-port one, reading
// the host through the world's fake.
func nodePortWorld(t *testing.T, owner string, edit func(*Options)) *world {
	t.Helper()
	return setupWith(t, owner, func(w *world, o *Options) {
		e, ok := NodePort(30443, "127.0.0.1:41234").(nodePortExposure)
		if !ok {
			t.Fatal("NodePort is not the node-port exposure")
		}
		e.kube = func(context.Context, cluster.Session) (kubernetes.Interface, error) { return w.kube, nil }
		o.Exposure = e
		if edit != nil {
			edit(o)
		}
	})
}

// apiService puts the API server's Service on the fake host, as the
// rendered one would be, with its https port on nodePort.
func apiService(t *testing.T, w *world, namespace, name string, nodePort int32) {
	t.Helper()
	if _, err := w.kube.CoreV1().Services(namespace).Create(t.Context(), &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeNodePort, Ports: []corev1.ServicePort{
			{Name: "https", Port: 443, NodePort: nodePort},
		}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// renderedService is the API server's Service among the applied objects.
func renderedService(t *testing.T, objs []*unstructured.Unstructured, name string) *unstructured.Unstructured {
	t.Helper()
	for _, o := range objs {
		if o.GetKind() == "Service" && o.GetName() == name {
			return o
		}
	}
	t.Fatalf("no Service %s among %d objects", name, len(objs))
	return nil
}

func TestNodePortExposureRendersTheNodePortAndTheAddressSAN(t *testing.T) {
	w := nodePortWorld(t, "me", nil)
	ref := cluster.Ref{Name: "dev"}
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	svc := renderedService(t, w.applied, "dev")
	if typ, _, _ := unstructured.NestedString(svc.Object, "spec", "type"); typ != "NodePort" {
		t.Errorf("Service type %q, want NodePort", typ)
	}
	ports, _, _ := unstructured.NestedSlice(svc.Object, "spec", "ports")
	var https map[string]any
	for _, p := range ports {
		if m, ok := p.(map[string]any); ok && m["name"] == "https" {
			https = m
		}
	}
	if https == nil || fmt.Sprint(https["nodePort"]) != "30443" {
		t.Errorf("the https port is %v, want node port 30443", https)
	}
	if config := controlPlaneConfig(t, w.applied); !strings.Contains(config, "extraSANs:\n    - 127.0.0.1") {
		t.Errorf("the address's host is not an extra SAN:\n%s", config)
	}
}

func TestNodePortExposurePointsTheKubeconfigAtTheAddress(t *testing.T) {
	w := nodePortWorld(t, "me", nil)
	ref := cluster.Ref{Name: "dev"}
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	apiService(t, w, "vcluster-dev", "dev", 30443)
	s, err := w.p.Open(t.Context(), ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	kc, err := s.Kubeconfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(kc)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Clusters["vc"]
	if c.Server != "https://127.0.0.1:41234" || c.TLSServerName != "127.0.0.1" ||
		string(c.CertificateAuthorityData) != "ca" {
		t.Errorf("cluster = %+v", c)
	}
	if err := w.p.Delete(t.Context(), ref); err != nil {
		t.Errorf("Delete: %v", err)
	}
}

func TestNodePortExposureRefusesAServiceOnAnotherNodePort(t *testing.T) {
	w := nodePortWorld(t, "me", nil)
	ref := cluster.Ref{Name: "dev"}
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	apiService(t, w, "vcluster-dev", "dev", 31000)
	if _, err := w.p.Open(t.Context(), ref); err == nil || !strings.Contains(err.Error(), "31000, not 30443") {
		t.Errorf("Open = %v, want an error naming both node ports", err)
	}
}

func TestNodePortExposureIPv6Address(t *testing.T) {
	plan, err := NodePort(30443, "[::1]:41234").Prepare(t.Context(), nil, Instance{})
	if err != nil || len(plan.SANs) != 1 || plan.SANs[0] != "::1" || plan.NodePort != 30443 ||
		plan.ServiceType != "NodePort" {
		t.Errorf("plan = %+v, %v", plan, err)
	}
	if err := NodePort(30443, "127.0.0.1:41234").Release(t.Context(), nil, Instance{}); err != nil {
		t.Errorf("Release: %v", err)
	}
}

func TestAnExactNamespaceHoldsTheVirtualCluster(t *testing.T) {
	w := nodePortWorld(t, "me", func(o *Options) { o.Namespace = "team-a" })
	info, err := w.p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil || !info.Created {
		t.Fatalf("Ensure = %+v, %v", info, err)
	}
	if _, err := w.kube.CoreV1().Namespaces().Get(t.Context(), "team-a", metav1.GetOptions{}); err != nil {
		t.Errorf("the exact namespace: %v", err)
	}
	if _, err := w.kube.CoreV1().Namespaces().Get(t.Context(), "vcluster-dev", metav1.GetOptions{}); err == nil {
		t.Error("the prefixed namespace was made too")
	}
	for _, o := range w.applied {
		if ns := o.GetNamespace(); ns != "" && ns != "team-a" {
			t.Errorf("%s %s is in %q, not team-a", o.GetKind(), o.GetName(), ns)
		}
	}
}

// A virtual cluster that already runs in a known namespace, made by no
// owner of ours, is refused and not deleted until it is adopted; adopting
// takes it over and applies it with this provider's exposure.
func TestAnExistingVirtualClusterInAnExactNamespaceIsAdopted(t *testing.T) {
	w := nodePortWorld(t, "me", func(o *Options) { o.Namespace = "team-a" })
	if _, err := w.kube.CoreV1().Namespaces().Create(t.Context(), &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "team-a"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	ref := cluster.Ref{Name: "dev"}
	var no *cluster.NotOwnedError
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref}); !errors.As(err, &no) || no.Owner != "" {
		t.Fatalf("Ensure without Adopt = %v, want a *NotOwnedError naming no owner", err)
	}
	if err := w.p.Delete(t.Context(), ref); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Delete before adopting = %v, want ErrNotOwned", err)
	}
	if len(w.applied) != 0 {
		t.Fatal("a refused Ensure or Delete applied objects")
	}

	info, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref, Adopt: true})
	if err != nil || info.Owner != "me" || info.Created {
		t.Fatalf("adopting = %+v, %v", info, err)
	}
	ns, err := w.kube.CoreV1().Namespaces().Get(t.Context(), "team-a", metav1.GetOptions{})
	if err != nil || ns.Labels[cluster.OwnerLabel()] != "me" || ns.Annotations[valuesAnnotation] == "" {
		t.Fatalf("namespace after adopting = %+v, %v; want our label and recorded values", ns, err)
	}
	svc := renderedService(t, w.applied, "dev")
	if typ, _, _ := unstructured.NestedString(
		svc.Object,
		"spec",
		"type",
	); typ != "NodePort" ||
		svc.GetNamespace() != "team-a" {
		t.Errorf("the adopted cluster's Service is %s in %s, want NodePort in team-a", typ, svc.GetNamespace())
	}

	n := len(w.applied)
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref, Adopt: true}); err != nil {
		t.Fatal(err)
	}
	if len(w.applied) != n {
		t.Error("ensuring an adopted, unchanged cluster applied it again")
	}

	them := nodePortWorld(t, "them", func(o *Options) { o.Namespace = "team-a" })
	them.kube = w.kube
	if err := them.p.Delete(t.Context(), ref); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("another owner's Delete = %v, want ErrNotOwned", err)
	}
}

func TestNamespaceAndPrefixAreExclusive(t *testing.T) {
	var oe *cluster.OptionsError
	_, err := New(
		&fakeHost{},
		cluster.Ref{},
		Options{Namespace: "a", NamespacePrefix: "b-"},
		cluster.Settings{Owner: "me"},
	)
	if !errors.As(err, &oe) || !strings.Contains(err.Error(), "namespace and namespacePrefix") {
		t.Errorf("New = %v, want an options error naming both", err)
	}
}
