// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chart_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/blairham/cluster-providers/chart"
)

func web() fstest.MapFS {
	return fstest.MapFS{
		"Chart.yaml":  {Data: []byte("apiVersion: v2\nname: web\nversion: 1.2.3\n")},
		"values.yaml": {Data: []byte("replicas: 1\nimage: example.dev/web:1\nextra: false\n")},
		"crds/widgets.yaml": {Data: []byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.dev}
`)},
		"templates/_helpers.tpl": {Data: []byte(`{{- define "web.name" -}}{{ .Release.Name }}-web{{- end -}}`)},
		"templates/NOTES.txt":    {Data: []byte("Thanks for installing {{ .Release.Name }}.\n")},
		"templates/deploy.yaml": {Data: []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: {{ include "web.name" . }}
  namespace: {{ .Release.Namespace }}
spec:
  replicas: {{ .Values.replicas }}
  template:
    spec:
      containers:
      - name: web
        image: {{ .Values.image }}
---
# an empty document
---
apiVersion: v1
kind: Service
metadata:
  name: {{ include "web.name" . }}
  namespace: {{ .Release.Namespace }}
`)},
		"templates/ns.yaml": {Data: []byte("apiVersion: v1\nkind: Namespace\nmetadata: {name: {{ .Release.Namespace }}}\n")},
		"templates/extra.yaml": {Data: []byte(`{{- if .Values.extra }}
apiVersion: v1
kind: ConfigMap
metadata: {name: extra}
{{- end }}`)},
		"templates/tests/ping.yaml": {Data: []byte(`apiVersion: v1
kind: Pod
metadata:
  name: ping
  annotations: {"helm.sh/hook": "test"}
`)},
	}
}

func kinds(t *testing.T, fsys fstest.MapFS, values map[string]any) ([]string, map[string]map[string]any) {
	t.Helper()
	objs, err := chart.Render(t.Context(), fsys, chart.Release{Name: "dev", Namespace: "apps"}, values)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	byKind := map[string]map[string]any{}
	for _, o := range objs {
		got = append(got, o.GetKind()+"/"+o.GetName())
		byKind[o.GetKind()] = o.Object
	}
	return got, byKind
}

func TestRenderOrdersAndFilters(t *testing.T) {
	got, _ := kinds(t, web(), nil)
	want := []string{
		"CustomResourceDefinition/widgets.example.dev",
		"Namespace/apps",
		"Deployment/dev-web",
		"Service/dev-web",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf(
			"objects %v,\nwant %v (CRDs, namespaces, then by kind; no helpers, notes, test hooks or empty documents)",
			got,
			want,
		)
	}
}

func TestValuesLayerOverTheChartsOwn(t *testing.T) {
	got, byKind := kinds(t, web(), map[string]any{"replicas": 3, "extra": true})
	spec, _ := byKind["Deployment"]["spec"].(map[string]any)
	if fmt.Sprint(spec["replicas"]) != "3" {
		t.Errorf("replicas = %#v, want 3 from the caller", spec["replicas"])
	}
	if !strings.Contains(strings.Join(got, " "), "ConfigMap/extra") {
		t.Errorf("a template enabled by a value did not render: %v", got)
	}
	c := spec["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	if c["image"] != "example.dev/web:1" {
		t.Errorf("image = %v, want the chart's default", c["image"])
	}
}

func TestRenderIsPure(t *testing.T) {
	a, _ := chart.Render(t.Context(), web(), chart.Release{Name: "dev", Namespace: "apps"}, map[string]any{"extra": true})
	b, _ := chart.Render(t.Context(), web(), chart.Release{Name: "dev", Namespace: "apps"}, map[string]any{"extra": true})
	if len(a) == 0 || !reflect.DeepEqual(a, b) {
		t.Error("two renders of the same chart and values differ")
	}
}

func TestRenderNeverReadsTheProcess(t *testing.T) {
	t.Setenv("CHART_PROBE", "leaked")
	fsys := web()
	fsys["templates/env.yaml"] = &fstest.MapFile{Data: []byte(`apiVersion: v1
kind: ConfigMap
metadata: {name: env}
data: {v: "{{ env "CHART_PROBE" }}"}
`)}
	_, err := chart.Render(t.Context(), fsys, chart.Release{Name: "dev", Namespace: "apps"}, nil)
	if err == nil || !strings.Contains(err.Error(), `"env" not defined`) {
		t.Errorf("a template calling env: %v, want it to be undefined", err)
	}
}

func TestRenderErrors(t *testing.T) {
	broken := web()
	broken["templates/bad.yaml"] = &fstest.MapFile{Data: []byte("{{ .Values.missing.deeper }}")}
	noKind := web()
	noKind["templates/nokind.yaml"] = &fstest.MapFile{Data: []byte("metadata: {name: x}\n")}
	noChart := web()
	delete(noChart, "Chart.yaml")
	for name, c := range map[string]struct {
		fsys fstest.MapFS
		rel  chart.Release
	}{
		"broken template":       {broken, chart.Release{Name: "dev", Namespace: "apps"}},
		"object without a kind": {noKind, chart.Release{Name: "dev", Namespace: "apps"}},
		"no Chart.yaml":         {noChart, chart.Release{Name: "dev", Namespace: "apps"}},
		"no namespace":          {web(), chart.Release{Name: "dev"}},
	} {
		if _, err := chart.Render(t.Context(), c.fsys, c.rel, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestFromArchiveUnpacksAPackagedChart(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, f := range web() {
		if err := tw.WriteHeader(&tar.Header{Name: "web/" + name, Mode: 0o644, Size: int64(len(f.Data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.Data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	fsys, err := chart.FromArchive(&buf)
	if err != nil {
		t.Fatal(err)
	}
	objs, err := chart.Render(t.Context(), fsys, chart.Release{Name: "dev", Namespace: "apps"}, nil)
	if err != nil || len(objs) != 4 {
		t.Errorf("rendering the unpacked chart: %d objects, %v; want 4", len(objs), err)
	}
	if _, err := chart.FromArchive(strings.NewReader("not an archive")); err == nil {
		t.Error("garbage unpacked")
	}
}
