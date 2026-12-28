// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubeconfig

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/blairham/cluster-providers/kube/lock"
)

// NameError means a store entry's name, or a tool's, is not one this
// package accepts: it must be non-empty, at most 253 bytes, of ASCII
// letters, digits, '.', '_' and '-', and not start with '.' or '-'.
type NameError struct {
	Name string
}

func (e *NameError) Error() string {
	return fmt.Sprintf("kubeconfig: %q is not a valid name", e.Name)
}

// StateDirError means the environment given to [DefaultDir] names neither
// an absolute XDG_STATE_HOME nor an absolute HOME.
type StateDirError struct{}

func (*StateDirError) Error() string {
	return "kubeconfig: no state directory: neither XDG_STATE_HOME nor HOME is an absolute path"
}

// validName reports whether name is safe as a single path element.
func validName(name string) bool {
	if name == "" || len(name) > 253 || name[0] == '.' || name[0] == '-' {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// DefaultDir is the directory a tool's [Store] lives in by default:
// $XDG_STATE_HOME/<tool>/kubeconfig, or $HOME/.local/state/<tool>/kubeconfig
// when XDG_STATE_HOME is unset or not absolute. env is a list of KEY=value
// pairs, as [os.Environ] returns, where a later entry wins; the process's
// own environment is never read.
func DefaultDir(env []string, tool string) (string, error) {
	if !validName(tool) {
		return "", &NameError{Name: tool}
	}
	var state, home string
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "XDG_STATE_HOME":
			state = v
		case "HOME":
			home = v
		}
	}
	switch {
	case filepath.IsAbs(state):
	case filepath.IsAbs(home):
		state = filepath.Join(home, ".local", "state")
	default:
		return "", &StateDirError{}
	}
	return filepath.Join(state, tool, "kubeconfig"), nil
}

// Store holds one self-contained kubeconfig file per environment, each
// mode 0600, in Dir, which it creates mode 0700.
type Store struct {
	Dir string
}

// lockName is the store's lock file in Dir. Names cannot start with '.', so
// it never collides with an entry.
const lockName = ".lock"

// fileSuffix ends every entry's file name.
const fileSuffix = ".yaml"

// Path returns the file that holds name's kubeconfig, whether it exists or
// not.
func (s Store) Path(name string) (string, error) {
	if s.Dir == "" {
		return "", errors.New("kubeconfig: the store has no directory")
	}
	if !validName(name) {
		return "", &NameError{Name: name}
	}
	return filepath.Join(s.Dir, name+fileSuffix), nil
}

// Read returns name's kubeconfig. A missing one is an error that matches
// [fs.ErrNotExist].
func (s Store) Read(name string) ([]byte, error) {
	p, err := s.Path(name)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p) //nolint:gosec // the path is the store's, from a validated name
	if err != nil {
		return nil, fmt.Errorf("kubeconfig: %w", err)
	}
	return b, nil
}

// Write replaces name's kubeconfig, atomically, under the store's lock.
func (s Store) Write(name string, kubeconfig []byte) error {
	p, err := s.Path(name)
	if err != nil {
		return err
	}
	return s.locked(func() error { return writeFile(p, kubeconfig) })
}

// Remove deletes name's kubeconfig, under the store's lock. A missing one is
// not an error.
func (s Store) Remove(name string) error {
	p, err := s.Path(name)
	if err != nil {
		return err
	}
	return s.locked(func() error {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("kubeconfig: %w", err)
		}
		return nil
	})
}

func (s Store) locked(f func() error) error {
	return withLock(filepath.Join(s.Dir, lockName), f)
}

// withLock runs f holding the lock at path. A write is short, so it waits
// for another holder without a deadline.
func withLock(path string, f func() error) (err error) {
	unlock, err := lock.Lock(context.Background(), path)
	if err != nil {
		return fmt.Errorf("kubeconfig: %w", err)
	}
	defer func() { err = errors.Join(err, unlock()) }()
	return f()
}

// writeFile replaces path with data, mode 0600, through a temporary file in
// the same directory and a rename, so a reader sees the old file or the new
// one and never part of either. The directory is created mode 0700 when
// missing.
func writeFile(path string, data []byte) (err error) {
	dir := filepath.Dir(path)
	if err = os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("kubeconfig: %w", err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("kubeconfig: %w", err)
	}
	err = fill(f, data)
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		if rerr := os.Remove(f.Name()); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
		return fmt.Errorf("kubeconfig: %w", err)
	}
	return nil
}

// fill makes f private, writes data to it, syncs and closes it. f is closed
// whatever happens.
func fill(f *os.File, data []byte) error {
	err := f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}
