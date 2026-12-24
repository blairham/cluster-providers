// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package cluster is the contract every cluster provider implements, and the
// registry a program chooses one from at run time.
//
// A [Provider] makes, finds and connects to clusters of one kind. It is made
// by a [Driver], registered by name in a [Registry] the program creates, the
// way database/sql drivers are, but with no global registry:
//
//	reg := cluster.NewRegistry()
//	if err := reg.Register(kind.Driver()); err != nil { ... }
//	p, err := reg.Open(ctx, "kind", opts, cluster.Settings{Owner: "example"})
//	info, err := p.Ensure(ctx, cluster.Request{Ref: cluster.Ref{Name: "dev"}})
//	sess, err := p.Open(ctx, info.Ref)
//	defer sess.Close()
//
// The rules every provider keeps:
//
//   - Reading never creates. [Provider.Lookup] and [Provider.Describe] change
//     nothing, and a missing cluster is a [*NotFoundError].
//   - Never touch what it did not create. [Provider.Delete] removes only a
//     cluster that carries the caller's owner mark ([Settings.Owner]), and
//     [Provider.Ensure] adopts an unmarked cluster only when asked to.
//   - The current kube context is never changed, and no kubeconfig is read
//     from the environment or the home directory: paths come from options.
//   - Errors are typed and carry no command-line advice.
//
// A [Session] is what an engine is handed. It satisfies stack-spec's
// engine.Session, so any engine built on that contract runs on any cluster
// from here. A layered provider (a virtual cluster on a host) reports its
// host's session and a [NameMap] from workload objects to host objects, so
// a caller can place host-side objects.
package cluster
