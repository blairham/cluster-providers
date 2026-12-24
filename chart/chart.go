// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package chart renders a vendored Helm chart into Kubernetes objects with
// Helm's template engine, and nothing more: no Helm release is recorded, no
// repository is fetched, and nothing is applied. The caller applies the
// objects itself, with its owner label, so it can delete exactly what it
// made.
//
// Rendering never reaches the cluster or the process: the template
// functions that would (lookup, getHostByName, env) find nothing or are
// absent, so a chart that depends on them renders without that data or
// fails. Objects keep the namespace their templates give them; one with
// none is left for the caller, which knows which kinds are namespaced. A
// chart's test hooks are dropped; its other hooks come out as ordinary
// objects.
//
// It is its own Go module, so only the packages that install a chart pull in
// the Helm SDK.
package chart

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/loader/archive"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
)

// Release names a rendering: what Helm's templates see as .Release.
type Release struct {
	Name, Namespace string
}

// Render renders the chart at the root of fsys (a vendored, unpacked chart,
// usually embedded) with values layered over its own values.yaml. The
// objects come out in a stable order: CRDs first, then namespaces, then the
// rest by kind and name. Rendering is pure: same chart and values, same
// objects.
func Render(ctx context.Context, fsys fs.FS, rel Release, values map[string]any) ([]*unstructured.Unstructured, error) {
	if rel.Name == "" || rel.Namespace == "" {
		return nil, errors.New("chart: a release needs a name and a namespace")
	}
	ch, err := load(fsys)
	if err != nil {
		return nil, err
	}
	vals, err := util.ToRenderValues(ch, values, common.ReleaseOptions{
		Name: rel.Name, Namespace: rel.Namespace, Revision: 1, IsInstall: true,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("chart %s: values: %w", ch.Name(), err)
	}
	rendered, err := engine.Engine{}.RenderWithContext(ctx, ch, vals)
	if err != nil {
		return nil, fmt.Errorf("chart %s: %w", ch.Name(), err)
	}

	var objs []*unstructured.Unstructured
	for _, crd := range ch.CRDObjects() {
		got, derr := decode(crd.Filename, crd.File.Data)
		if derr != nil {
			return nil, fmt.Errorf("chart %s: %w", ch.Name(), derr)
		}
		objs = append(objs, got...)
	}
	names := make([]string, 0, len(rendered))
	for name := range rendered {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		base := path.Base(name)
		if strings.HasPrefix(base, "_") || strings.EqualFold(base, "NOTES.txt") {
			continue
		}
		got, derr := decode(name, []byte(rendered[name]))
		if derr != nil {
			return nil, fmt.Errorf("chart %s: %w", ch.Name(), derr)
		}
		for _, o := range got {
			if !isTestHook(o) {
				objs = append(objs, o)
			}
		}
	}
	slices.SortStableFunc(objs, compare)
	return objs, nil
}

// load reads every file of the chart into memory and loads it.
func load(fsys fs.FS) (*chartv2.Chart, error) {
	var files []*archive.BufferedFile
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, rerr := fs.ReadFile(fsys, p)
		if rerr != nil {
			return rerr
		}
		files = append(files, &archive.BufferedFile{Name: p, Data: data})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("chart: reading the chart: %w", err)
	}
	ch, err := loader.LoadFiles(files)
	if err != nil {
		return nil, fmt.Errorf("chart: loading the chart: %w", err)
	}
	return ch, nil
}

// decode splits a rendered file into its objects, skipping empty documents.
func decode(name string, data []byte) ([]*unstructured.Unstructured, error) {
	var objs []*unstructured.Unstructured
	dec := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(data), 4096)
	for {
		var m map[string]any
		err := dec.Decode(&m)
		if errors.Is(err, io.EOF) {
			return objs, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if len(m) == 0 {
			continue
		}
		o := &unstructured.Unstructured{Object: m}
		if o.GetKind() == "" || o.GetAPIVersion() == "" {
			return nil, fmt.Errorf("%s: an object without a kind or apiVersion", name)
		}
		objs = append(objs, o)
	}
}

func isTestHook(o *unstructured.Unstructured) bool {
	for h := range strings.SplitSeq(o.GetAnnotations()["helm.sh/hook"], ",") {
		if h = strings.TrimSpace(h); h == "test" || h == "test-success" || h == "test-failure" {
			return true
		}
	}
	return false
}

// rank orders CRDs, then namespaces, then everything else.
func rank(o *unstructured.Unstructured) int {
	switch o.GetKind() {
	case "CustomResourceDefinition":
		return 0
	case "Namespace":
		return 1
	}
	return 2
}

func compare(a, b *unstructured.Unstructured) int {
	return cmp.Or(
		cmp.Compare(rank(a), rank(b)),
		cmp.Compare(a.GetKind(), b.GetKind()),
		cmp.Compare(a.GetNamespace(), b.GetNamespace()),
		cmp.Compare(a.GetName(), b.GetName()),
	)
}
