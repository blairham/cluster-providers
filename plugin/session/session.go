// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package session carries a [cluster.Session] across a plugin connection,
// for plugin protocols other than this module's own that hand a plugin a
// session to work on, as an add-on is handed one.
//
// The side that holds the session lends it on the connection's broker
// ([Lend]) and sends the returned [pluginv1.SessionData] in its request; the
// other side reaches it with [Receive]. The session stays the lender's: the
// receiver's Close only drops its connection. Everything a session offers
// crosses: its cluster, capabilities, kubeconfig, name map, node access,
// host session, and a docker session's endpoint.
//
// A protocol that does not import this module's proto can carry the data as
// bytes: [Marshal] and [Unmarshal].
package session

import (
	goplugin "github.com/hashicorp/go-plugin"
	"google.golang.org/protobuf/proto"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin/internal/rpc"
	"github.com/blairham/cluster-providers/plugin/pluginv1"
)

// Lend serves s on broker until stop is called, and returns it as data
// naming that connection. Call stop once the other side is done with it,
// typically when the call that carried d returns.
func Lend(broker *goplugin.GRPCBroker, s cluster.Session) (d *pluginv1.SessionData, stop func(), err error) {
	return rpc.LendSession(broker, s)
}

// Receive reaches the session d names, lent by the other side on broker.
// closeConn drops the connection; the session itself stays open, since the
// lender owns it.
func Receive(
	broker *goplugin.GRPCBroker,
	d *pluginv1.SessionData,
) (s cluster.Session, closeConn func() error, err error) {
	return rpc.ReceiveSession(broker, d)
}

// Marshal encodes d for a protocol that carries it as bytes.
func Marshal(d *pluginv1.SessionData) ([]byte, error) { return proto.Marshal(d) }

// Unmarshal decodes what [Marshal] encoded.
func Unmarshal(b []byte) (*pluginv1.SessionData, error) {
	d := &pluginv1.SessionData{}
	if err := proto.Unmarshal(b, d); err != nil {
		return nil, err
	}
	return d, nil
}
