// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chaosmesh

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/blairham/stack-spec/engine"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/apply"
	"github.com/blairham/cluster-providers/internal/session"
)

func newMesh(t *testing.T, o Options) *mesh {
	t.Helper()
	m, ok := New(o).(*mesh)
	if !ok {
		t.Fatal("New did not return the add-on")
	}
	return m
}

func TestRender(t *testing.T) {
	m := newMesh(
		t,
		Options{
			Owner:      "me",
			Namespace:  "chaos",
			SocketPath: "/run/k3s/containerd/containerd.sock",
			Nodes:      []string{"worker"},
		},
	)
	objs, err := m.render(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if objs[0].GetKind() != "CustomResourceDefinition" {
		t.Errorf("the first object is a %s, not a CRD", objs[0].GetKind())
	}
	if !strings.HasSuffix(objs[len(objs)-1].GetKind(), "WebhookConfiguration") {
		t.Errorf("the last object is a %s, not a webhook configuration", objs[len(objs)-1].GetKind())
	}
	byName := map[string]*unstructured.Unstructured{}
	for _, o := range objs {
		byName[o.GetKind()+"/"+o.GetName()] = o
		if strings.Contains(o.GetName(), "dashboard") && (o.GetKind() == "Deployment" || o.GetKind() == "Service") {
			t.Errorf("the dashboard is rendered: %s %s", o.GetKind(), o.GetName())
		}
	}
	ds := byName["DaemonSet/"+daemon]
	if ds == nil {
		t.Fatal("no daemon")
	}
	b, _ := ds.MarshalJSON()
	for _, want := range []string{"containerd", "/run/k3s/containerd", `"worker"`, "kubernetes.io/hostname", "ghcr.io/chaos-mesh/chaos-daemon:v" + Version()} {
		if !strings.Contains(string(b), want) {
			t.Errorf("the daemon lacks %s", want)
		}
	}
	if r, _, _ := unstructured.NestedFieldNoCopy(
		byName["Deployment/"+controller].Object,
		"spec",
		"replicas",
	); fmt.Sprint(
		r,
	) != "1" {
		t.Errorf("the controller runs %v replicas", r)
	}
}

func TestOptionsAreChecked(t *testing.T) {
	if err := (Options{}).withDefaults().check(); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v", err)
	}
	var bad *cluster.OptionsError
	o := Options{
		Owner:      "me",
		Namespace:  "Not_A_Name",
		SocketPath: "run/x.sock",
		Nodes:      []string{""},
		Timeout:    -1,
	}.withDefaults()
	if err := o.check(); !errors.As(err, &bad) || len(bad.Problems) != 4 {
		t.Errorf("bad options: %v, want four problems", err)
	}
}

func TestALayeredClusterInstallsOnTheHost(t *testing.T) {
	host := session.New(engine.Cluster{Name: "host"}, nil, cluster.Capabilities{})
	vc := session.New(engine.Cluster{Name: "vc"}, nil, cluster.Capabilities{Layered: true}, session.WithHost(host, nil))
	m := newMesh(t, Options{Owner: "me"})
	if m.target(vc) != host || m.target(host) != host {
		t.Error("the add-on does not go to the host of a layered cluster, and only there")
	}
	in := newMesh(t, Options{Owner: "me", Placement: PlacementCluster})
	if in.target(vc) != vc || in.target(host) != host {
		t.Error("placement cluster does not put the add-on on the layered cluster itself")
	}
	if err := (Options{Owner: "me", Placement: "nodes"}).withDefaults().check(); err == nil ||
		!strings.Contains(err.Error(), `placement "nodes"`) {
		t.Errorf("an unknown placement: %v", err)
	}
}

func installed(labels map[string]string, ready bool) []runtime.Object {
	var n int32
	if ready {
		n = 1
	}
	return []runtime.Object{
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: controller, Namespace: release, Labels: labels},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Image: "ghcr.io/chaos-mesh/chaos-mesh:v" + Version()}},
			}}},
			Status: appsv1.DeploymentStatus{UpdatedReplicas: n, AvailableReplicas: n},
		},
		&appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: daemon, Namespace: release, Labels: labels, Generation: 1},
			Status: appsv1.DaemonSetStatus{
				ObservedGeneration:     1,
				DesiredNumberScheduled: 1,
				NumberReady:            n,
				UpdatedNumberScheduled: 1,
			},
		},
	}
}

func TestStatus(t *testing.T) {
	m := newMesh(t, Options{Owner: "me"})
	for _, tc := range []struct {
		name      string
		objs      []runtime.Object
		installed bool
		ready     bool
	}{
		{"nothing", nil, false, false},
		{"ready", installed(m.labels(), true), true, true},
		{"starting", installed(m.labels(), false), true, false},
		{"another owner's", installed(apply.Labels("them", release), true), false, false},
	} {
		st, err := m.status(t.Context(), fake.NewClientset(tc.objs...))
		if err != nil || st.Installed != tc.installed || st.Ready != tc.ready {
			t.Errorf("%s: %+v, %v", tc.name, st, err)
		}
		if tc.installed && st.Version != Version() {
			t.Errorf("%s: version %q", tc.name, st.Version)
		}
	}
}

// readyAs is a ready install rendered from made's values, and an Install
// by m against it; it returns whether Install went on to the cluster-wide
// check that precedes applying, and Install's error.
func readyAs(t *testing.T, m, made *mesh) (applied bool, err error) {
	t.Helper()
	objs := installed(m.labels(), true)
	d, ok := objs[0].(*appsv1.Deployment)
	if !ok {
		t.Fatal("the first object is not the controller")
	}
	d.Annotations = map[string]string{valuesAnnotation: made.valuesHash()}
	dyn := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	m.client = func(context.Context, cluster.Session) (*apply.Client, error) {
		return &apply.Client{Kube: fake.NewClientset(objs...), Dyn: dyn, Mapper: meta.NewDefaultRESTMapper(nil)}, nil
	}
	_, err = m.Install(t.Context(), session.New(engine.Cluster{Name: "c"}, nil, cluster.Capabilities{}))
	return len(dyn.Actions()) > 0, err
}

func TestAReadyInstallIsLeftAlone(t *testing.T) {
	m := newMesh(t, Options{Owner: "me"})
	if applied, err := readyAs(t, m, m); err != nil || applied {
		t.Errorf("a ready install of the same values: %v, re-applied %v", err, applied)
	}
}

func TestChangedOptionsAreReapplied(t *testing.T) {
	made := newMesh(t, Options{Owner: "me"})
	if applied, _ := readyAs(t, newMesh(t, Options{Owner: "me", Nodes: []string{"worker"}}), made); !applied {
		t.Error("a ready install made with other options was left alone")
	}
}

func crashing(reason string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "chaos-daemon-x", Namespace: release, Labels: map[string]string{
			"app.kubernetes.io/component": daemon, "app.kubernetes.io/instance": release,
		}},
		Spec: corev1.PodSpec{NodeName: "worker"},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{
			{
				Name:  "chaos-daemon",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: reason}},
				LastTerminationState: corev1.ContainerState{
					Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"},
				},
			},
		}},
	}
}

func daemonSet(desired int32) *appsv1.DaemonSet {
	return &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{Name: daemon, Namespace: release, Generation: 1},
		Status:     appsv1.DaemonSetStatus{ObservedGeneration: 1, DesiredNumberScheduled: desired},
	}
}

func TestDaemonCause(t *testing.T) {
	m := newMesh(t, Options{Owner: "me"})
	mount := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "e", Namespace: release},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "chaos-daemon-x"},
		Type:           corev1.EventTypeWarning, Reason: "FailedMount", Message: "hostPath type check failed",
	}
	healthy := crashing("")
	healthy.Status.ContainerStatuses[0].State.Waiting = nil
	for _, tc := range []struct {
		name, reason, node string
		objs               []runtime.Object
	}{
		{"no daemon yet", "", "", nil},
		{"healthy", "", "", []runtime.Object{daemonSet(1), healthy}},
		{"crash loop", "CrashLoopBackOff", "worker", []runtime.Object{daemonSet(1), crashing("CrashLoopBackOff")}},
		{"still creating", "", "", []runtime.Object{daemonSet(1), crashing("ContainerCreating")}},
		{"mount event", "FailedMount", "worker", []runtime.Object{daemonSet(1), crashing("ContainerCreating"), mount}},
		{"no node", "NoNodes", "", []runtime.Object{daemonSet(0)}},
	} {
		cause, err := m.daemonCause(t.Context(), fake.NewClientset(tc.objs...))
		switch {
		case err != nil:
			t.Errorf("%s: %v", tc.name, err)
		case tc.reason == "" && cause != nil:
			t.Errorf("%s: a cause where there is none: %v", tc.name, cause)
		case tc.reason != "" && (cause == nil || cause.Reason != tc.reason || cause.Node != tc.node):
			t.Errorf("%s: cause %+v, want reason %s on %q", tc.name, cause, tc.reason, tc.node)
		}
	}
}

func TestTheWaitEndsWithTheCauseNotATimeout(t *testing.T) {
	kube := fake.NewClientset(
		append(installed(newMesh(t, Options{Owner: "me"}).labels(), false), crashing("CrashLoopBackOff"))...,
	)

	m := newMesh(t, Options{Owner: "me", Timeout: time.Minute})
	m.interval, m.grace = time.Millisecond, 0
	start := time.Now()
	_, err := m.wait(t.Context(), kube)
	var de *DaemonError
	if !errors.As(err, &de) || de.Reason != "CrashLoopBackOff" || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v, want the daemon's cause", err)
	}
	if time.Since(start) > 30*time.Second {
		t.Error("the cause waited for the timeout")
	}

	m = newMesh(t, Options{Owner: "me", Timeout: 50 * time.Millisecond})
	m.interval, m.grace = time.Millisecond, time.Hour
	_, err = m.wait(t.Context(), kube)
	if !errors.As(err, &de) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("at the timeout: %v, want the cause wrapping the deadline", err)
	}
}

func TestAnotherOwnersChaosMeshIsRefused(t *testing.T) {
	crd := &unstructured.Unstructured{}
	crd.SetGroupVersionKind(
		schema.GroupVersionKind{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"},
	)
	crd.SetName(probeCRD)
	crd.SetLabels(apply.Labels("them", release))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{crdResource(): "CustomResourceDefinitionList"}, crd)
	m := newMesh(t, Options{Owner: "me"})
	err := m.refuseForeign(t.Context(), &apply.Client{Kube: fake.NewClientset(), Dyn: dyn})
	if !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("got %v, want ErrNotOwned", err)
	}
	crd.SetLabels(m.labels())
	dyn = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{crdResource(): "CustomResourceDefinitionList"}, crd)
	if err = m.refuseForeign(t.Context(), &apply.Client{Kube: fake.NewClientset(), Dyn: dyn}); err != nil {
		t.Errorf("its own: %v", err)
	}
}

func TestNamespacedObjectsGoToTheNamespace(t *testing.T) {
	mapper := meta.NewDefaultRESTMapper(nil)
	for _, k := range []schema.GroupVersionKind{
		{Group: "apps", Version: "v1", Kind: "Deployment"},
		{Group: "apps", Version: "v1", Kind: "DaemonSet"},
		{Version: "v1", Kind: "Service"},
		{Version: "v1", Kind: "ServiceAccount"},
		{Version: "v1", Kind: "Secret"},
		{Version: "v1", Kind: "ConfigMap"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "Role"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "RoleBinding"},
	} {
		mapper.Add(k, meta.RESTScopeNamespace)
	}
	for _, k := range []schema.GroupVersionKind{
		{Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"},
		{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRoleBinding"},
	} {
		mapper.Add(k, meta.RESTScopeRoot)
	}
	m := newMesh(t, Options{Owner: "me", Namespace: "chaos"})
	objs, err := m.all(t.Context(), &apply.Client{Kube: fake.NewClientset(), Mapper: mapper})
	if err != nil {
		t.Fatal(err)
	}
	if objs[0].GetKind() != "Namespace" {
		t.Errorf("the namespace is not first")
	}
	for _, o := range objs {
		switch o.GetKind() {
		case "Deployment", "DaemonSet", "Service", "Secret":
			if o.GetNamespace() != "chaos" {
				t.Errorf("%s %s is in %q", o.GetKind(), o.GetName(), o.GetNamespace())
			}
		case "CustomResourceDefinition", "ClusterRole":
			if o.GetNamespace() != "" {
				t.Errorf("cluster-scoped %s %s got a namespace", o.GetKind(), o.GetName())
			}
		}
	}
}

func TestTheControllerCarriesTheValuesHash(t *testing.T) {
	m := newMesh(t, Options{Owner: "me"})
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	objs, err := m.all(t.Context(), &apply.Client{Kube: fake.NewClientset(), Mapper: mapper})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range objs {
		if o.GetKind() == "Deployment" && o.GetName() == controller {
			if o.GetAnnotations()[valuesAnnotation] != m.valuesHash() || m.valuesHash() == "" {
				t.Errorf("annotations = %v", o.GetAnnotations())
			}
			return
		}
	}
	t.Error("no controller")
}
