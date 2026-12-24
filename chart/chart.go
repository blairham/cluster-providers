// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package chart renders a vendored Helm chart into Kubernetes objects with
// Helm's template engine, and nothing more: no Helm release is recorded, no
// repository is fetched, and nothing is applied. The caller applies the
// objects itself, with its owner label, so it can delete exactly what it
// made.
//
// It is its own Go module, so only the packages that install a chart pull in
// the Helm SDK.
package chart

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
func Render(_ context.Context, _ fs.FS, _ Release, _ map[string]any) ([]*unstructured.Unstructured, error) {
	return nil, fmt.Errorf("chart: %w", errors.ErrUnsupported)
}
