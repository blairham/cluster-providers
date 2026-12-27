// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// retry is how often a waiting Lock tries again.
const retry = 10 * time.Millisecond

// Lock takes an exclusive lock on path, waiting while another holder has it,
// until ctx ends. It creates path with mode 0600, and its parent directory
// with mode 0700, when they are missing. The returned unlock releases the
// lock and closes the file; calling it again does nothing.
func Lock(ctx context.Context, path string) (unlock func() error, err error) {
	if path == "" {
		return nil, errors.New("lock: no path")
	}
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("lock: %w", err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) //nolint:gosec // path is the caller's lock file
	if err != nil {
		return nil, fmt.Errorf("lock: %w", err)
	}
	if err = wait(ctx, f); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	var once sync.Once
	return func() error {
		var uerr error
		once.Do(func() { uerr = errors.Join(release(f), f.Close()) })
		return uerr
	}, nil
}

// wait tries the lock at once and then every retry, until it is taken or
// ctx ends.
func wait(ctx context.Context, f *os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t := time.NewTicker(retry)
	defer t.Stop()
	for {
		ok, err := try(f)
		if err != nil {
			return fmt.Errorf("lock %s: %w", f.Name(), err)
		}
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}
