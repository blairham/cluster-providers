// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster_test

import (
	"context"
	"testing"

	"github.com/blairham/cluster-providers/cluster"
)

func TestReportReachesTheContextsProgressFunc(t *testing.T) {
	var got []cluster.Event
	ctx := cluster.WithProgress(t.Context(), func(e cluster.Event) { got = append(got, e) })
	want := cluster.Event{Source: "kind", Op: cluster.OpEnsure, Step: "create", Message: "creating dev"}
	cluster.Report(ctx, want)
	// A derived context keeps the function.
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	done := want
	done.Done = true
	cluster.Report(child, done)
	if len(got) != 2 || got[0] != want || got[1] != done {
		t.Errorf("events %+v, want %+v then %+v", got, want, done)
	}
}

func TestReportWithoutAFuncDoesNothing(t *testing.T) {
	cluster.Report(t.Context(), cluster.Event{Message: "nobody listens"})
	cluster.Report(cluster.WithProgress(t.Context(), nil), cluster.Event{Message: "nil listens"})
}
