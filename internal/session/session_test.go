// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package session_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/session"
)

func TestKubeconfigIsACopy(t *testing.T) {
	kc := []byte("original")
	s := session.New(engine.Cluster{Name: "c"}, kc, cluster.Capabilities{})
	kc[0] = 'X'
	got, err := s.Kubeconfig(t.Context())
	if err != nil || string(got) != "original" {
		t.Fatalf("Kubeconfig = %q, %v; the caller's slice leaked in", got, err)
	}
	got[0] = 'Y'
	again, _ := s.Kubeconfig(t.Context())
	if string(again) != "original" {
		t.Errorf("a handed-out kubeconfig could change the session's: %q", again)
	}
}

func TestCloseReleasesInReverseThenTheHostOnce(t *testing.T) {
	var order []string
	host := session.New(engine.Cluster{Name: "host"}, nil, cluster.Capabilities{},
		session.WithCloser(func() error { order = append(order, "host"); return nil }))
	boom := errors.New("boom")
	s := session.New(engine.Cluster{Name: "vc"}, nil, cluster.Capabilities{Layered: true},
		session.WithHost(host, nil),
		session.WithCloser(func() error { order = append(order, "first"); return nil }),
		session.WithCloser(func() error { order = append(order, "second"); return boom }))

	if h, ok := s.Host(); !ok || h != host {
		t.Error("the host is not reported")
	}
	if err := s.Close(); !errors.Is(err, boom) {
		t.Errorf("Close = %v, want the closer's error", err)
	}
	if err := s.Close(); !errors.Is(err, boom) {
		t.Errorf("a second Close = %v, want the first call's result", err)
	}
	if got := strings.Join(order, ","); got != "second,first,host" {
		t.Errorf("released %q, want second,first,host, each once", got)
	}
}

// With a mint, every Kubeconfig call is a new one: a short-lived token is
// fresh each time it is handed out, and minting's error is returned.
func TestAMintedKubeconfigIsNewEachCall(t *testing.T) {
	n := 0
	boom := errors.New("no credentials")
	s := session.New(engine.Cluster{Name: "c"}, []byte("stale"), cluster.Capabilities{},
		session.WithKubeconfigFunc(func(context.Context) ([]byte, error) {
			n++
			if n == 3 {
				return nil, boom
			}
			return []byte(strings.Repeat("t", n)), nil
		}))
	for want := range []string{"t", "tt"} {
		got, err := s.Kubeconfig(t.Context())
		if err != nil || string(got) != strings.Repeat("t", want+1) {
			t.Errorf("call %d: %q, %v", want+1, got, err)
		}
	}
	if _, err := s.Kubeconfig(t.Context()); !errors.Is(err, boom) {
		t.Errorf("a failed mint: %v, want its error", err)
	}
}
