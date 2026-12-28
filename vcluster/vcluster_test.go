// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster

import (
	"context"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blairham/stack-spec/engine"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/session"
)

// fakeHost is the host provider: it hands out sessions and records grants.
type fakeHost struct {
	cluster.Provider
	grants []cluster.Grant
	mu     sync.Mutex
}

func (*fakeHost) Name() string { return "host" }

func (*fakeHost) Open(context.Context, cluster.Ref) (cluster.Session, error) {
	return session.New(engine.Cluster{Provider: "host", Name: "h", ID: "host-id"}, nil, cluster.Capabilities{}), nil
}

func (h *fakeHost) Grant(_ context.Context, _ cluster.Ref, g cluster.Grant) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.grants = append(h.grants, g)
	return nil
}

func (h *fakeHost) Revoke(_ context.Context, _ cluster.Ref, g cluster.Grant) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.grants = slices.DeleteFunc(h.grants, func(x cluster.Grant) bool { return x == g })
	return nil
}

func (h *fakeHost) Grants(context.Context, cluster.Ref) ([]cluster.Grant, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(append(h.grants, cluster.Grant{Namespace: "elsewhere", ServiceAccount: "x", Role: "r"})), nil
}

// fakeExposure records its calls and hands out a fixed address.
type fakeExposure struct {
	calls  []string
	closed bool
}

func (*fakeExposure) Name() string { return "fake" }

func (e *fakeExposure) Prepare(_ context.Context, _ cluster.Session, vc Instance) (*Plan, error) {
	e.calls = append(e.calls, "prepare "+vc.Namespace)
	return &Plan{ServiceType: "NodePort", NodePort: 30443, SANs: []string{"web.example.dev"}}, nil
}

func (e *fakeExposure) Connect(_ context.Context, _ cluster.Session, vc Instance) (*Connection, error) {
	e.calls = append(e.calls, "connect "+vc.Namespace)
	return &Connection{
		Server:     "https://web.example.dev:30443",
		ServerName: "web.example.dev",
		Close:      func() error { e.closed = true; return nil },
	}, nil
}

func (e *fakeExposure) Release(_ context.Context, _ cluster.Session, vc Instance) error {
	e.calls = append(e.calls, "release "+vc.Namespace)
	return nil
}

const vcKubeconfig = `apiVersion: v1
kind: Config
current-context: vc
clusters:
- name: vc
  cluster: {server: "https://localhost:8443", certificate-authority-data: Y2E=}
users:
- name: vc
  user: {client-certificate-data: Y2VydA==, client-key-data: a2V5}
contexts:
- {name: vc, context: {cluster: vc, user: vc}}
`

type world struct {
	p       *provider
	kube    *fake.Clientset
	host    *fakeHost
	exp     *fakeExposure
	applied []*unstructured.Unstructured
	removed []string
}

// setup returns a provider over a fake host whose control plane comes up as
// soon as its StatefulSet is applied.
func setup(t *testing.T, owner string) *world {
	t.Helper()
	return setupWith(t, owner, nil)
}

// setupWith is setup with options edit changes, given the world so they
// can use its fakes.
func setupWith(t *testing.T, owner string, edit func(*world, *Options)) *world {
	t.Helper()
	w := &world{kube: fake.NewClientset(), host: &fakeHost{}, exp: &fakeExposure{}}
	o := Options{Exposure: w.exp, Timeout: 10 * time.Second}
	if edit != nil {
		edit(w, &o)
	}
	prov, err := New(w.host, cluster.Ref{Name: "h"}, o, cluster.Settings{Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	w.p = prov.(*provider)
	w.p.clients = func(context.Context, cluster.Session) (*hostClient, error) {
		return &hostClient{
			kube: w.kube,
			apply: func(ctx context.Context, o *unstructured.Unstructured) error {
				w.applied = append(w.applied, o)
				if o.GetKind() == "StatefulSet" {
					ns := o.GetNamespace()
					if _, err := w.kube.AppsV1().StatefulSets(ns).Create(ctx, &appsv1.StatefulSet{
						ObjectMeta: metav1.ObjectMeta{Name: o.GetName(), Namespace: ns},
						Status:     appsv1.StatefulSetStatus{ReadyReplicas: 1},
					}, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
						return err
					}
					_, err := w.kube.CoreV1().Secrets(ns).Create(ctx, &corev1.Secret{
						ObjectMeta: metav1.ObjectMeta{Name: "vc-" + o.GetName(), Namespace: ns},
						Data:       map[string][]byte{"config": []byte(vcKubeconfig)},
					}, metav1.CreateOptions{})
					if apierrors.IsAlreadyExists(err) {
						return nil // applied again: server-side apply would update it
					}
					return err
				}
				return nil
			},
			removeClusterScoped: func(_ context.Context, o *unstructured.Unstructured, labels map[string]string) error {
				if labels[cluster.OwnerLabel()] != owner {
					t.Errorf("removing %s with labels %v", o.GetName(), labels)
				}
				w.removed = append(w.removed, o.GetKind()+"/"+o.GetName())
				return nil
			},
		}, nil
	}
	return w
}

func TestEnsureInstallsTheChartLabeledAndWaits(t *testing.T) {
	w := setup(t, "me")
	info, err := w.p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Created || info.Owner != "me" || !info.Capabilities.Layered || info.Host == nil || info.Host.ID != "host-id" {
		t.Errorf("info = %+v", info)
	}
	ns, err := w.kube.CoreV1().Namespaces().Get(t.Context(), "vcluster-dev", metav1.GetOptions{})
	if err != nil || ns.Labels[cluster.OwnerLabel()] != "me" {
		t.Fatalf("namespace = %v, %v; want it labeled with the owner", ns, err)
	}
	if len(w.applied) == 0 {
		t.Fatal("nothing applied")
	}
	var svc, sts *unstructured.Unstructured
	for _, o := range w.applied {
		if o.GetLabels()[cluster.OwnerLabel()] != "me" || o.GetLabels()[instanceLabel] != "vcluster-dev" {
			t.Errorf("%s %s is not labeled: %v", o.GetKind(), o.GetName(), o.GetLabels())
		}
		switch o.GetKind() {
		case "Service":
			if o.GetName() == "dev" {
				svc = o
			}
		case "StatefulSet":
			sts = o
		}
	}
	if svc == nil || sts == nil {
		t.Fatalf("no API server Service or control plane StatefulSet among %d objects", len(w.applied))
	}
	if typ, _, _ := unstructured.NestedString(svc.Object, "spec", "type"); typ != "NodePort" {
		t.Errorf("Service type %q, want the plan's NodePort", typ)
	}
	if !strings.Contains(toYAML(t, svc), "30443") {
		t.Error("the plan's node port is not on the Service")
	}
	if s := toYAML(t, sts); !strings.Contains(s, "ghcr.io/"+controlPlaneImage) {
		t.Errorf("the control plane is not the open source image")
	}
	// The control plane reads its configuration, SANs included, from this
	// secret.
	var config string
	for _, o := range w.applied {
		if o.GetKind() == "Secret" && o.GetName() == "vc-config-dev" {
			enc, _, _ := unstructured.NestedString(o.Object, "data", "config.yaml")
			b, err := base64.StdEncoding.DecodeString(enc)
			if err != nil {
				t.Fatal(err)
			}
			config = string(b)
		}
	}
	if !strings.Contains(config, "extraSANs:\n    - web.example.dev") {
		t.Errorf("the plan's SAN is not in the control plane's configuration:\n%s", config)
	}
	if !slices.Equal(w.exp.calls, []string{"prepare vcluster-dev"}) {
		t.Errorf("exposure calls %v", w.exp.calls)
	}

	again, err := w.p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}})
	if err != nil || again.Created {
		t.Errorf("second Ensure = %+v, %v; want the same, not created", again, err)
	}
}

func toYAML(t *testing.T, o *unstructured.Unstructured) string {
	t.Helper()
	b, err := o.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEnsureRefusesAnUnownedNamespaceUnlessAdopting(t *testing.T) {
	w := setup(t, "me")
	if _, err := w.kube.CoreV1().Namespaces().Create(t.Context(), &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: "vcluster-dev", Labels: map[string]string{cluster.OwnerLabel(): "them"},
	}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var no *cluster.NotOwnedError
	if _, err := w.p.Ensure(
		t.Context(),
		cluster.Request{Ref: cluster.Ref{Name: "dev"}},
	); !errors.As(err, &no) ||
		no.Owner != "them" {
		t.Fatalf("got %v, want a *NotOwnedError naming them", err)
	}
	if err := w.p.Delete(t.Context(), cluster.Ref{Name: "dev"}); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Delete = %v, want ErrNotOwned", err)
	}
	if len(w.applied) != 0 || len(w.exp.calls) != 0 {
		t.Error("a refused Ensure or Delete touched the host")
	}
	info, err := w.p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}, Adopt: true})
	if err != nil || info.Owner != "me" || info.Created {
		t.Errorf("adopting = %+v, %v", info, err)
	}
}

func TestLookupOfAMissingClusterIsNotFound(t *testing.T) {
	w := setup(t, "me")
	if _, err := w.p.Lookup(t.Context(), cluster.Ref{Name: "dev"}); !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
	if acts := w.kube.Actions(); slices.ContainsFunc(
		acts,
		func(a k8stesting.Action) bool { return a.GetVerb() != "get" },
	) {
		t.Errorf("Lookup wrote: %v", acts)
	}
}

func TestOpenPointsTheKubeconfigAtTheExposureAndKeepsTheCA(t *testing.T) {
	w := setup(t, "me")
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	s, err := w.p.Open(t.Context(), cluster.Ref{Name: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	kc, err := s.Kubeconfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(kc)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Clusters["vc"]
	if c.Server != "https://web.example.dev:30443" || c.TLSServerName != "web.example.dev" ||
		string(c.CertificateAuthorityData) != "ca" {
		t.Errorf("cluster = %+v", c)
	}
	if h, ok := s.Host(); !ok || h.Cluster().Provider != "host" {
		t.Error("the session does not report its host")
	}
	if got, ok := s.Names().
		HostObject(cluster.Object{Resource: "serviceaccounts", Namespace: "apps", Name: "web"}); !ok || got.Name != "web-x-apps-x-dev" ||
		got.Namespace != "vcluster-dev" {
		t.Errorf("HostObject = %+v, %v", got, ok)
	}
	if _, ok := s.Names().
		HostObject(cluster.Object{Group: "apps", Resource: "deployments", Namespace: "apps", Name: "web"}); ok {
		t.Error("a Deployment is not synced to the host")
	}
	if err = s.Close(); err != nil || !w.exp.closed {
		t.Errorf("Close = %v, connection closed %v", err, w.exp.closed)
	}
}

func TestPointAtRefusesAKubeconfigWithoutTheCA(t *testing.T) {
	conn := &Connection{Server: "https://x", ServerName: "x"}
	for name, kc := range map[string]string{
		"empty":    "",
		"insecure": strings.Replace(vcKubeconfig, "certificate-authority-data: Y2E=", "insecure-skip-tls-verify: true", 1),
		"no CA":    strings.Replace(vcKubeconfig, ", certificate-authority-data: Y2E=", "", 1),
	} {
		if _, err := pointAt([]byte(kc), conn); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDeleteReleasesRemovesAndForgets(t *testing.T) {
	w := setup(t, "me")
	if err := w.p.Delete(t.Context(), cluster.Ref{Name: "dev"}); err != nil {
		t.Errorf("deleting a missing cluster: %v", err)
	}
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "dev"}}); err != nil {
		t.Fatal(err)
	}
	if err := w.p.Delete(t.Context(), cluster.Ref{Name: "dev"}); err != nil {
		t.Fatal(err)
	}
	if w.exp.calls[len(w.exp.calls)-1] != "release vcluster-dev" {
		t.Errorf("exposure calls %v, want a release", w.exp.calls)
	}
	if len(w.removed) == 0 {
		t.Error("no rendered object was offered for removal")
	}
	if _, err := w.p.Lookup(t.Context(), cluster.Ref{Name: "dev"}); !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("after Delete, Lookup = %v", err)
	}
}

func TestGrantsGoToTheHostTwin(t *testing.T) {
	w := setup(t, "me")
	g := cluster.Grant{Namespace: "apps", ServiceAccount: "web", Role: "reader"}
	if err := w.p.Grant(t.Context(), cluster.Ref{Name: "dev"}, g); err != nil {
		t.Fatal(err)
	}
	want := cluster.Grant{Namespace: "vcluster-dev", ServiceAccount: "web-x-apps-x-dev", Role: "reader"}
	got, err := w.p.Grants(t.Context(), cluster.Ref{Name: "dev"})
	if err != nil || !slices.Equal(got, []cluster.Grant{want}) {
		t.Errorf("Grants = %v, %v; want only %v", got, err, want)
	}
	if err = w.p.Revoke(t.Context(), cluster.Ref{Name: "dev"}, g); err != nil {
		t.Fatal(err)
	}
	if got, _ = w.p.Grants(t.Context(), cluster.Ref{Name: "dev"}); len(got) != 0 {
		t.Errorf("after Revoke: %v", got)
	}
}

func TestHostNameShortensLongNames(t *testing.T) {
	long := HostName(strings.Repeat("a", 60), "apps", "dev")
	if len(long) != 63 || !strings.HasPrefix(long, strings.Repeat("a", 52)+"-") {
		t.Errorf("HostName = %q (%d)", long, len(long))
	}
	if HostName("web", "apps", "dev") != "web-x-apps-x-dev" {
		t.Error("a short name is not kept whole")
	}
}

func TestNewChecks(t *testing.T) {
	if _, err := New(&fakeHost{}, cluster.Ref{}, Options{}, cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v", err)
	}
	if _, err := New(nil, cluster.Ref{}, Options{}, cluster.Settings{Owner: "me"}); err == nil {
		t.Error("no host: accepted")
	}
}

// controlPlaneConfig is the control plane's configuration among objs.
func controlPlaneConfig(t *testing.T, objs []*unstructured.Unstructured) string {
	t.Helper()
	config := ""
	for _, o := range objs {
		if o.GetKind() == "Secret" && strings.HasPrefix(o.GetName(), "vc-config-") {
			enc, _, _ := unstructured.NestedString(o.Object, "data", "config.yaml")
			b, err := base64.StdEncoding.DecodeString(enc)
			if err != nil {
				t.Fatal(err)
			}
			config = string(b)
		}
	}
	return config
}

// A caller's values reach the chart, merged over this package's, but never
// replace what the exposure needs; and an owned virtual cluster is applied
// again when they change, and only then.
func TestValuesAreMergedAndAChangeIsApplied(t *testing.T) {
	w := setup(t, "me")
	w.p.opts.Values = map[string]any{
		"policies": map[string]any{"limitRange": map[string]any{"enabled": true}},
		"controlPlane": map[string]any{
			"service": map[string]any{"spec": map[string]any{"type": "LoadBalancer"}},
			"proxy":   map[string]any{"extraSANs": []any{"caller.example"}},
		},
	}
	ref := cluster.Ref{Name: "dev"}
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	config := controlPlaneConfig(t, w.applied)
	if policy(t, config, "limitRange") != true {
		t.Errorf("the caller's limitRange is not in the configuration:\n%s", config)
	}
	if !strings.Contains(config, "extraSANs:\n    - web.example.dev") || strings.Contains(config, "caller.example") {
		t.Errorf("the exposure's SANs were replaced:\n%s", config)
	}
	for _, o := range w.applied {
		if o.GetKind() == "Service" && o.GetName() == "dev" {
			if typ, _, _ := unstructured.NestedString(o.Object, "spec", "type"); typ != "NodePort" {
				t.Errorf("Service type %q, want the plan's NodePort", typ)
			}
		}
	}

	n := len(w.applied)
	if _, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	if len(w.applied) != n {
		t.Errorf("unchanged values applied %d objects again", len(w.applied)-n)
	}

	w.p.opts.Values["policies"] = map[string]any{"resourceQuota": map[string]any{"enabled": true}}
	info, err := w.p.Ensure(t.Context(), cluster.Request{Ref: ref})
	if err != nil || info.Created {
		t.Fatalf("Ensure after a change = %+v, %v", info, err)
	}
	if len(w.applied) == n {
		t.Fatal("changed values were not applied")
	}
	if config := controlPlaneConfig(t, w.applied[n:]); policy(t, config, "resourceQuota") != true {
		t.Errorf("the changed values are not in the configuration:\n%s", config)
	}
}

func TestMergeKeepsSiblingsAndCopiesMaps(t *testing.T) {
	src := map[string]any{"a": map[string]any{"b": 2}}
	dst := map[string]any{"a": map[string]any{"c": 3}, "d": 4}
	merge(dst, src)
	a, _ := dst["a"].(map[string]any)
	if a["b"] != 2 || a["c"] != 3 || dst["d"] != 4 {
		t.Errorf("merged = %v", dst)
	}
	fresh := map[string]any{}
	merge(fresh, src)
	fa, _ := fresh["a"].(map[string]any)
	fa["b"] = 9
	if sa, _ := src["a"].(map[string]any); sa["b"] != 2 {
		t.Error("merge shared a map with its source")
	}
}

// policy is policies.<name>.enabled in a control plane configuration.
func policy(t *testing.T, config, name string) any {
	t.Helper()
	var c struct {
		Policies map[string]map[string]any `json:"policies"`
	}
	if err := yaml.Unmarshal([]byte(config), &c); err != nil {
		t.Fatal(err)
	}
	return c.Policies[name]["enabled"]
}
