// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package lock_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/blairham/cluster-providers/kube/lock"
)

// The helper process's role and lock path come in through these variables:
// the test binary re-runs itself as the second process.
const (
	roleEnv = "KUBE_LOCK_TEST_ROLE"
	pathEnv = "KUBE_LOCK_TEST_PATH"
)

// TestMain runs a helper role instead of the tests when the test binary was
// started as a helper.
func TestMain(m *testing.M) {
	switch os.Getenv(roleEnv) {
	case "hold":
		os.Exit(hold(os.Getenv(pathEnv)))
	case "count":
		os.Exit(count(os.Getenv(pathEnv)))
	}
	os.Exit(m.Run())
}

// hold takes the lock, says so on stdout, and keeps it until stdin closes.
func hold(path string) int {
	unlock, err := lock.Lock(context.Background(), path)
	if err != nil {
		return 2
	}
	if _, err = os.Stdout.WriteString("locked\n"); err != nil {
		return 3
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	if unlock() != nil {
		return 4
	}
	return 0
}

// increments is how many read-modify-write rounds each counting process
// makes.
const increments = 200

// count increments the number in path+".n" under the lock, reading and
// writing it in separate steps so that unserialized writers lose updates.
func count(path string) int {
	n := path + ".n"
	for range increments {
		unlock, err := lock.Lock(context.Background(), path)
		if err != nil {
			return 2
		}
		b, err := os.ReadFile(n)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return 3
		}
		v, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		if err = os.WriteFile(n, []byte(strconv.Itoa(v+1)), 0o600); err != nil {
			return 4
		}
		if unlock() != nil {
			return 5
		}
	}
	return 0
}

func helper(t *testing.T, role, path string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), roleEnv+"="+role, pathEnv+"="+path)
	return cmd
}

func TestAnotherProcessWaitsForTheHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "lock")
	cmd := helper(t, "hold", path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || line != "locked\n" {
		t.Fatalf("helper said %q: %v", line, err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err = lock.Lock(ctx, path); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Lock while another process holds it = %v, want a deadline error", err)
	}

	if err = stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err != nil {
		t.Fatalf("helper: %v", err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	unlock, err := lock.Lock(ctx, path)
	if err != nil {
		t.Fatalf("Lock after the holder exited: %v", err)
	}
	if err = unlock(); err != nil {
		t.Fatal(err)
	}
	if err = unlock(); err != nil {
		t.Errorf("a second unlock: %v", err)
	}
}

func TestTwoProcessesSerialize(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	a, b := helper(t, "count", path), helper(t, "count", path)
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(a.Wait(), b.Wait()); err != nil {
		t.Fatalf("helpers: %v", err)
	}
	got, err := os.ReadFile(path + ".n")
	if err != nil {
		t.Fatal(err)
	}
	if want := strconv.Itoa(2 * increments); string(got) != want {
		t.Errorf("count = %s, want %s: an update was lost", got, want)
	}
}

func TestLockCreatesPrivateFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "lock")
	unlock, err := lock.Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700 | os.ModeDir} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode() != want {
			t.Errorf("%s mode = %v, want %v", p, fi.Mode(), want)
		}
	}
}

func TestLockInOneProcessExcludes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, err := lock.Lock(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	got := make(chan error, 1)
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, lerr := lock.Lock(ctx, path)
		got <- lerr
	})
	wg.Wait()
	if err = <-got; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a second Lock = %v, want a deadline error", err)
	}
	if err = unlock(); err != nil {
		t.Fatal(err)
	}
}

func TestLockHonorsACanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := lock.Lock(ctx, filepath.Join(t.TempDir(), "lock")); !errors.Is(err, context.Canceled) {
		t.Errorf("Lock = %v, want context.Canceled", err)
	}
}

func TestLockNeedsAPath(t *testing.T) {
	if _, err := lock.Lock(t.Context(), ""); err == nil {
		t.Error("Lock(\"\") succeeded")
	}
}
