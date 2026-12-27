// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package apply

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"
)

var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

func fake(t *testing.T, objs ...runtime.Object) (*Client, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	mapper.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	dyn := dynamicfake.NewSimpleDynamicClient(scheme, objs...)
	return &Client{dyn: dyn, mapper: mapper, manager: "example"}, dyn
}

func cm(name string, labels map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Labels: labels},
	}
}

func TestNewNeedsAFieldManager(t *testing.T) {
	if _, err := New(&rest.Config{Host: "https://api.example.dev"}, ""); err == nil {
		t.Error("New without a field manager succeeded")
	}
	if _, err := New(nil, "example"); err == nil {
		t.Error("New without a config succeeded")
	}
	if _, err := New(&rest.Config{Host: "https://api.example.dev"}, "example"); err != nil {
		t.Error(err)
	}
}

func TestApplyIsForcedServerSideWithTheLabels(t *testing.T) {
	c, dyn := fake(t)
	objs, err := Objects(cm("web", map[string]string{"app": "web"}))
	if err != nil {
		t.Fatal(err)
	}
	// The fake's tracker does not implement apply patches, so the test reads
	// the request instead.
	var got k8stesting.PatchAction
	dyn.PrependReactor("patch", "configmaps", func(a k8stesting.Action) (bool, runtime.Object, error) {
		p, ok := a.(k8stesting.PatchAction)
		if !ok {
			return true, nil, errors.New("not a patch")
		}
		got = p
		return true, objs[0], nil
	})
	if err = c.Apply(t.Context(), objs, map[string]string{"owner": "me"}); err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("nothing was applied")
	}
	if got.GetPatchType() != types.ApplyPatchType {
		t.Errorf("patch type = %s", got.GetPatchType())
	}
	if got.GetNamespace() != "ns" || got.GetName() != "web" {
		t.Errorf("applied %s/%s", got.GetNamespace(), got.GetName())
	}
	body := string(got.GetPatch())
	for _, want := range []string{`"owner":"me"`, `"app":"web"`} {
		if !strings.Contains(body, want) {
			t.Errorf("patch %s lacks %s", body, want)
		}
	}
	if l := objs[0].GetLabels(); l["owner"] != "me" || l["app"] != "web" {
		t.Errorf("labels = %v", l)
	}
}

func TestApplyNamesAnUnknownKind(t *testing.T) {
	c, _ := fake(t)
	objs, err := Decode([]byte("apiVersion: example.dev/v1\nkind: Widget\nmetadata: {name: w}\n"))
	if err != nil {
		t.Fatal(err)
	}
	err = c.Apply(t.Context(), objs, nil)
	if err == nil || !strings.Contains(err.Error(), "Widget w") {
		t.Errorf("err = %v", err)
	}
}

func TestRemoveTakesOnlyWhatCarriesTheLabels(t *testing.T) {
	mine := map[string]string{"owner": "me"}
	c, dyn := fake(t, cm("mine", mine), cm("theirs", map[string]string{"owner": "them"}), cm("unlabeled", nil))
	objs, err := Objects(cm("mine", nil), cm("theirs", nil), cm("unlabeled", nil), cm("missing", nil))
	if err != nil {
		t.Fatal(err)
	}
	widget, err := Decode([]byte("apiVersion: example.dev/v1\nkind: Widget\nmetadata: {name: w}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err = c.Remove(t.Context(), append(objs, widget...), mine); err != nil {
		t.Fatal(err)
	}
	r := dyn.Resource(configMaps).Namespace("ns")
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
	objs, err := Objects(cm("x", nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := objs[0].Object["status"]; ok {
		t.Error("status kept")
	}
	if _, ok := objs[0].Object["metadata"].(map[string]any)["creationTimestamp"]; ok {
		t.Error("creationTimestamp kept")
	}
	if objs[0].GetKind() != "ConfigMap" || objs[0].GetNamespace() != "ns" {
		t.Errorf("object = %v", objs[0].Object)
	}
}

func TestCarries(t *testing.T) {
	for _, tc := range []struct {
		have, want map[string]string
		ok         bool
	}{
		{map[string]string{"a": "1", "b": "2"}, map[string]string{"a": "1"}, true},
		{map[string]string{"a": "2"}, map[string]string{"a": "1"}, false},
		{nil, map[string]string{"a": ""}, false},
		{map[string]string{"a": ""}, map[string]string{"a": ""}, true},
		{nil, nil, true},
	} {
		if got := Carries(tc.have, tc.want); got != tc.ok {
			t.Errorf("Carries(%v, %v) = %v, want %v", tc.have, tc.want, got, tc.ok)
		}
	}
}

func TestDecodeReadsEveryDocument(t *testing.T) {
	in := `---
apiVersion: v1
kind: Namespace
metadata:
  name: web
---
# only a comment
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: web
  namespace: web
data:
  key: value
`
	objs, err := Decode([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 || objs[0].GetKind() != "Namespace" || objs[1].GetKind() != "ConfigMap" ||
		objs[1].GetNamespace() != "web" {
		t.Fatalf("objects = %v", objs)
	}
}

func TestDecodeRefusesObjectsWithoutAKind(t *testing.T) {
	if _, err := Decode([]byte("metadata: {name: web}\n")); err == nil {
		t.Error("an object without a kind was accepted")
	}
	if _, err := Decode([]byte("kind: [\n")); err == nil {
		t.Error("broken YAML was accepted")
	}
	objs, err := Decode(nil)
	if err != nil || len(objs) != 0 {
		t.Errorf("Decode(nil) = %v, %v", objs, err)
	}
}
