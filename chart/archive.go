// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package chart

import (
	"fmt"
	"io"
	"io/fs"
	"testing/fstest"

	"helm.sh/helm/v4/pkg/chart/loader/archive"
)

// FromArchive unpacks a packaged chart (a .tgz, as a chart repository
// serves it) into memory, rooted at the chart, for [Render]. Vendoring the
// archive byte for byte keeps it checkable against upstream's digest. Helm's
// archive checks apply: no path escapes the chart, and the unpacked size is
// bounded.
func FromArchive(r io.Reader) (fs.FS, error) {
	files, err := archive.LoadArchiveFiles(r)
	if err != nil {
		return nil, fmt.Errorf("chart: unpacking: %w", err)
	}
	m := make(fstest.MapFS, len(files))
	for _, f := range files {
		m[f.Name] = &fstest.MapFile{Data: f.Data, Mode: 0o444, ModTime: f.ModTime}
	}
	return m, nil
}
