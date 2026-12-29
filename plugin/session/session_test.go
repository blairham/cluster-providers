// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package session_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/blairham/stack-spec/engine"
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin/session"
)

// brokers is a go-plugin plugin that only hands each side its broker.
type brokers struct {
	goplugin.NetRPCUnsupportedPlugin
	server chan *goplugin.GRPCBroker
}

func (b *brokers) GRPCServer(br *goplugin.GRPCBroker, _ *grpc.Server) error {
	b.server <- br
	return nil
}

func (*brokers) GRPCClient(_ context.Context, br *goplugin.GRPCBroker, _ *grpc.ClientConn) (any, error) {
	return br, nil
}

// pair returns the two ends of one plugin connection's broker.
func pair(t *testing.T) (lender, receiver *goplugin.GRPCBroker) {
	t.Helper()
	p := &brokers{server: make(chan *goplugin.GRPCBroker, 1)}
	// The server is not stopped: go-plugin's GRPCServer.Stop races with the
	// helper's own Serve goroutine. Closing the client ends the connection.
	client, _ := goplugin.TestPluginGRPCConn(t, false, map[string]goplugin.Plugin{"b": p})
	t.Cleanup(func() {
		_ = client.Close() //nolint:errcheck // test teardown
	})
	raw, err := client.Dispense("b")
	if err != nil {
		t.Fatal(err)
	}
	b, ok := raw.(*goplugin.GRPCBroker)
	if !ok {
		t.Fatalf("Dispense returned %T", raw)
	}
	return b, <-p.server
}

type fakeSession struct {
	closed atomic.Bool
}

func (*fakeSession) Cluster() engine.Cluster {
	return engine.Cluster{Provider: "memory", Name: "web", ID: "id-1"}
}

func (*fakeSession) Kubeconfig(context.Context) ([]byte, error) {
	return []byte("kubeconfig-bytes"), nil
}

func (*fakeSession) Capabilities() cluster.Capabilities {
	// Not the zero value, so a capability lost on the wire shows.
	return cluster.Capabilities{LoadBalancer: cluster.LoadBalancerProvided}
}
func (*fakeSession) Host() (cluster.Session, bool) { return nil, false }
func (*fakeSession) Names() cluster.NameMap        { return nil }
func (s *fakeSession) Close() error                { s.closed.Store(true); return nil }

func TestALentSessionCrossesTheConnection(t *testing.T) {
	lender, receiver := pair(t)
	own := &fakeSession{}
	d, stop, err := session.Lend(lender, own)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()

	// The data travels as bytes in a protocol of its own.
	b, err := session.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := session.Unmarshal(b)
	if err != nil {
		t.Fatal(err)
	}

	got, closeConn, err := session.Receive(receiver, d2)
	if err != nil {
		t.Fatal(err)
	}
	if c := got.Cluster(); c != own.Cluster() {
		t.Errorf("Cluster() = %+v, want %+v", c, own.Cluster())
	}
	if lb := got.Capabilities().LoadBalancer; lb != cluster.LoadBalancerProvided {
		t.Errorf("LoadBalancer = %q", lb)
	}
	kc, err := got.Kubeconfig(context.Background())
	if err != nil || string(kc) != "kubeconfig-bytes" {
		t.Errorf("Kubeconfig() = %q, %v", kc, err)
	}
	if err := got.Close(); err != nil {
		t.Fatal(err)
	}
	if err := closeConn(); err != nil {
		t.Fatal(err)
	}
	// The receiver's Close never closes the lender's session.
	if own.closed.Load() {
		t.Error("the receiver closed the lender's session")
	}
}

func TestReceiveRefusesDataThatNamesNoConnection(t *testing.T) {
	_, receiver := pair(t)
	d, stop, err := session.Lend(mustLender(t), &fakeSession{})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	d.BrokerId = 0
	if _, _, err := session.Receive(receiver, d); err == nil {
		t.Fatal("Receive accepted session data with no broker id")
	}
	if _, _, err := session.Receive(nil, d); err == nil {
		t.Fatal("Receive accepted a nil broker")
	}
}

func TestLendRefusesNoSessionOrNoBroker(t *testing.T) {
	if _, _, err := session.Lend(nil, &fakeSession{}); err == nil {
		t.Error("Lend accepted a nil broker")
	}
	if _, _, err := session.Lend(mustLender(t), nil); err == nil {
		t.Error("Lend accepted a nil session")
	}
}

func TestUnmarshalRefusesGarbage(t *testing.T) {
	if _, err := session.Unmarshal([]byte{0xff, 0xff, 0xff}); err == nil {
		t.Fatal("Unmarshal accepted garbage")
	}
}

func mustLender(t *testing.T) *goplugin.GRPCBroker {
	t.Helper()
	l, _ := pair(t)
	if l == nil {
		t.Fatal(errors.New("no broker"))
	}
	return l
}
