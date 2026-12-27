// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin/pluginv1"
)

// progressStream is the server side of a long operation's stream.
type progressStream interface {
	Context() context.Context
	Send(*pluginv1.Progress) error
}

// streamed runs op with a context whose events go down the stream, then
// sends op's result. Events reported after op returns are dropped.
func streamed(s progressStream, op func(context.Context) (any, error)) error {
	var (
		mu   sync.Mutex
		done bool
	)
	ctx := cluster.WithProgress(s.Context(), func(e cluster.Event) {
		b, err := json.Marshal(e)
		if err != nil {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if !done {
			// A lost event is no failure: the result still reaches the
			// caller or fails the call.
			ev := &pluginv1.Progress{Message: &pluginv1.Progress_EventJson{EventJson: b}}
			_ = s.Send(ev) //nolint:errcheck // see above
		}
	})
	result, err := op(ctx)
	mu.Lock()
	done = true
	mu.Unlock()
	if err != nil {
		return toStatus(err)
	}
	b, err := json.Marshal(result)
	if err != nil {
		return toStatus(err)
	}
	return s.Send(&pluginv1.Progress{Message: &pluginv1.Progress_ResultJson{ResultJson: b}})
}

// progressClient is the client side of a long operation's stream.
type progressClient interface {
	Recv() (*pluginv1.Progress, error)
}

// receive reads a stream: each event is reported to ctx's progress
// function, and the result is decoded into result (nil to ignore it).
func receive(ctx context.Context, c progressClient, open error, result any) error {
	if open != nil {
		return fromStatus(open)
	}
	for {
		m, err := c.Recv()
		if errors.Is(err, io.EOF) {
			return errors.New("the plugin ended the operation without a result")
		}
		if err != nil {
			return fromStatus(err)
		}
		switch msg := m.GetMessage().(type) {
		case *pluginv1.Progress_EventJson:
			var e cluster.Event
			if json.Unmarshal(msg.EventJson, &e) == nil {
				cluster.Report(ctx, e)
			}
		case *pluginv1.Progress_ResultJson:
			if result == nil {
				return nil
			}
			return json.Unmarshal(msg.ResultJson, result)
		default:
		}
	}
}
