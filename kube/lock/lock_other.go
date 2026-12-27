// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build !unix && !windows

package lock

import (
	"errors"
	"fmt"
	"os"
	"runtime"
)

// try reports that this platform has no file locks Lock can use.
func try(*os.File) (bool, error) {
	return false, fmt.Errorf("file locks on %s: %w", runtime.GOOS, errors.ErrUnsupported)
}

func release(*os.File) error { return nil }
