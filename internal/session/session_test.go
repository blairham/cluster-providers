// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package session_test

import (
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
