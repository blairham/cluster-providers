// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package conformance is the suite a cluster provider runs against itself
// from its own tests. Passing it is what makes swapping one provider for
// another behave the same, not merely compile.
//
// It checks what the contract promises: Lookup of a missing cluster is a
// typed not-found and creates nothing; Ensure is idempotent; an unowned
// cluster is neither adopted nor deleted unless asked; a session is of the
// kind the driver names ([cluster.SessionKindOf]), reaches the API server
// with TLS verified (or, for a docker session, answers the Docker API's
// ping and refuses Kubeconfig with engine.ErrNotKubernetes), satisfies
// engine.Session, reports a stable ID and closes cleanly; Delete removes only what it owns; the options
// schema registers and refuses unknown options. A check whose feature the
// provider does not offer, such as creating clusters or granting roles, is
// skipped, never passed.
//
// Whether the provider creates clusters is read from [Harness.Ref]: missing
// when the suite starts means it does, and the suite creates and deletes it;
// present means it does not, and the suite only reads it.
//
//	func TestConformance(t *testing.T) {
//		conformance.Provider(t, conformance.Harness{
//			Driver:   kind.Driver(),
//			Settings: cluster.Settings{Owner: "conformance", StateDir: t.TempDir()},
//		})
//	}
package conformance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/dockerapi"
)

// Harness is what [Provider] needs from the provider under test.
type Harness struct {
	// Driver makes the provider.
	Driver cluster.Driver
	// Options are passed to Driver.Open. Nil uses Driver.Options().
	Options any
	// Unowned names a cluster that exists and that the provider must
	// refuse to delete or adopt. Empty skips those checks.
	Unowned cluster.Ref
	// Ref names the cluster the suite creates and deletes. Empty means
	// "conformance". It must not exist when the suite starts; for a
	// provider that cannot create, it must exist and is never deleted.
	Ref cluster.Ref
	// Grant is a grant the suite may make and revoke. Zero skips the grant
	// checks.
	Grant cluster.Grant
	// Settings are passed to Driver.Open.
	Settings cluster.Settings
	// Timeout bounds each step. Zero means ten minutes.
	Timeout time.Duration
}

func (h Harness) withDefaults() Harness {
	if h.Ref.Name == "" {
		h.Ref.Name = suiteName
	}
	if h.Timeout == 0 {
		h.Timeout = 10 * time.Minute
	}
	return h
}

// suiteName names what the suite makes for itself: its default cluster,
// its engine and its grant's role.
const suiteName = "conformance"

// run is one run of the suite; each step reads what earlier ones found.
type run struct {
	p cluster.Provider
	// top is the suite's own test, which outlives every step.
	top *testing.T
	// info is the cluster under test, as Ensure (or Lookup) found it.
	info *cluster.Info
	// missing names a cluster that does not exist.
	missing cluster.Ref
	h       Harness
	// creates is whether the provider made the cluster under test.
	creates bool
}

// Provider runs the suite as subtests of t, in order. A step the rest
// depend on stops the suite when it fails.
func Provider(t *testing.T, h Harness) {
	t.Helper()
	if h.Driver == nil {
		t.Fatal("conformance: the harness names no driver")
	}
	r := &run{top: t, h: h.withDefaults(), missing: cluster.Ref{Name: "conformance-missing-" + suffix(t)}}
	steps := []struct {
		fn       func(*testing.T)
		name     string
		required bool
	}{
		{name: "Driver", fn: r.driver, required: true},
		{name: "LookupMissing", fn: r.lookupMissing},
		{name: "Ensure", fn: r.ensure, required: true},
		{name: "Session", fn: r.session},
		{name: "Describe", fn: r.describe},
		{name: "Unowned", fn: r.unowned},
		{name: "Grants", fn: r.grants},
		{name: "Delete", fn: r.delete},
	}
	for _, s := range steps {
		if !t.Run(s.name, s.fn) && s.required {
			t.Fatalf("conformance: %s failed; the steps after it need it", s.name)
		}
	}
}

func suffix(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func (r *run) ctx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), r.h.Timeout)
	t.Cleanup(cancel)
	return ctx
}

// driver checks the driver and opens the provider.
func (r *run) driver(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx, d := r.ctx(t), r.h.Driver
	name := d.Name()
	if name == "" {
		t.Fatal("the driver has no name")
	}
	if o := d.Options(); o != nil {
		v := reflect.ValueOf(o)
		if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
			t.Errorf("Options() is %T, want a pointer to a struct", o)
		} else if d.Options() == o {
			t.Error("Options() returns the same value twice, not a new one")
		}
	}
	if _, err := d.Open(ctx, d.Options(), cluster.Settings{}); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("Open without an owner: %v, want ErrNoOwner", err)
	}

	reg := cluster.NewRegistry()
	if err := reg.Register(d); err != nil {
		t.Fatalf("Register: %v", err)
	}
	b := backends.NewRegistry()
	if err := reg.AddTo(b); err != nil {
		t.Fatalf("AddTo a backends registry: %v", err)
	}
	r.unknownOptions(t, b, name, d.Options() != nil)

	p, err := reg.Open(ctx, name, r.h.Options, r.h.Settings)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if p.Name() != name {
		t.Fatalf("the provider is named %q, the driver %q", p.Name(), name)
	}
	r.p = p
}

// unknownOptions checks that a backends.yaml option the provider does not
// define is refused, and, for one that takes none, that any is.
func (*run) unknownOptions(t *testing.T, b *backends.Registry, name string, takesOptions bool) {
	t.Helper()
	if err := b.AddEngine(backends.Entry{Name: suiteName}); err != nil {
		t.Fatalf("AddEngine: %v", err)
	}
	src := "default: test\nbackends:\n  test:\n    engine: " + suiteName + "\n" +
		"    cluster: { provider: " + name + ", options: { conformance-unknown-option: true } }\n"
	ctx := t.Context()
	f, err := backends.Load(ctx, fstest.MapFS{"backends.yaml": {Data: []byte(src)}}, "backends.yaml")
	if err != nil {
		t.Fatalf("the suite's backends.yaml: %v", err)
	}
	_, err = backends.Resolve(backends.Input{Project: f}, b)
	if err == nil {
		t.Error("an option the provider does not define was accepted")
		return
	}
	if takesOptions && !strings.Contains(err.Error(), "conformance-unknown-option") {
		t.Errorf("the refusal does not name the option: %v", err)
	}
}

// lookupMissing checks that reading a missing cluster is a typed not-found
// and creates nothing, and that deleting one is not an error.
func (r *run) lookupMissing(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx := r.ctx(t)
	for range 2 {
		_, err := r.p.Lookup(ctx, r.missing)
		var nf *cluster.NotFoundError
		if !errors.As(err, &nf) || !errors.Is(err, cluster.ErrNotFound) {
			t.Fatalf("Lookup of a missing cluster: %v, want a *NotFoundError", err)
		}
	}
	if _, err := r.p.Describe(ctx, r.missing); err == nil {
		t.Error("Describe of a missing cluster succeeded")
	}
	if s, err := r.p.Open(ctx, r.missing); err == nil {
		t.Error("Open of a missing cluster succeeded")
		if cerr := s.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	}
	if err := r.p.Delete(ctx, r.missing); err != nil {
		t.Errorf("Delete of a missing cluster: %v, want nil", err)
	}
	if _, err := r.p.Lookup(ctx, r.missing); !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("after reading a missing cluster it exists: %v", err)
	}
}

// ensure makes the cluster under test exist, or finds it, and checks that
// Ensure is idempotent.
func (r *run) ensure(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx := r.ctx(t)
	found, err := r.p.Lookup(ctx, r.h.Ref)
	switch {
	case errors.Is(err, cluster.ErrNotFound):
		r.creates = true
	case err != nil:
		t.Fatalf("Lookup: %v", err)
	}
	if r.creates {
		r.create(ctx, t)
	} else {
		r.find(ctx, t, found)
	}
	if r.info == nil {
		return
	}
	i := r.info
	if i.Provider != r.p.Name() || i.Ref != r.h.Ref || i.ID == "" {
		t.Errorf("Info = %+v: want provider %q, ref %q and an ID", i, r.p.Name(), r.h.Ref.Name)
	}
	if err = i.Capabilities.Validate(); err != nil {
		t.Errorf("capabilities: %v", err)
	}
	if i.Capabilities.Layered != (i.Host != nil) {
		t.Errorf("layered is %v, but Host is %v", i.Capabilities.Layered, i.Host)
	}
}

func (r *run) create(ctx context.Context, t *testing.T) {
	t.Helper()
	r.cleanupOnFailure(ctx)
	first, err := r.p.Ensure(ctx, cluster.Request{Ref: r.h.Ref})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !first.Created || first.Owner != r.h.Settings.Owner {
		t.Errorf("the first Ensure: created %v, owner %q; want created by %q", first.Created, first.Owner, r.h.Settings.Owner)
	}
	again, err := r.p.Ensure(ctx, cluster.Request{Ref: r.h.Ref})
	if err != nil {
		t.Fatalf("a second Ensure: %v", err)
	}
	if again.Created || again.ID != first.ID {
		t.Errorf("a second Ensure: created %v, ID %q; want the same cluster (%q) as it is", again.Created, again.ID, first.ID)
	}
	looked, err := r.p.Lookup(ctx, r.h.Ref)
	if err != nil || looked.ID != first.ID || looked.Owner != first.Owner {
		t.Errorf("Lookup after Ensure: %+v, %v", looked, err)
	}
	r.info = first
}

// cleanupOnFailure deletes the cluster the suite made if the run ends
// before its own Delete step does.
func (r *run) cleanupOnFailure(ctx context.Context) {
	p, ref, timeout, top := r.p, r.h.Ref, r.h.Timeout, r.top
	top.Cleanup(func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		if err := p.Delete(dctx, ref); err != nil {
			top.Errorf("conformance: deleting %s after the run: %v", ref.Name, err)
		}
	})
}

func (r *run) find(ctx context.Context, t *testing.T, found *cluster.Info) {
	t.Helper()
	got, err := r.p.Ensure(ctx, cluster.Request{Ref: r.h.Ref})
	if err != nil {
		t.Fatalf("Ensure of a cluster that exists: %v", err)
	}
	if got.Created || got.ID != found.ID {
		t.Errorf("Ensure of a cluster that exists: created %v, ID %q; want it as it is (%q)", got.Created, got.ID, found.ID)
	}
	made, err := r.p.Ensure(ctx, cluster.Request{Ref: r.missing})
	if err == nil {
		if derr := r.p.Delete(ctx, r.missing); derr != nil {
			t.Errorf("deleting %s: %v", r.missing.Name, derr)
		}
		t.Fatalf("the harness's Ref %q exists, but the provider creates clusters: it made %q", r.h.Ref.Name, made.Ref.Name)
	}
	if !errors.Is(err, cluster.ErrUnsupported) {
		t.Errorf("Ensure of a missing cluster by a provider that cannot create: %v, want ErrUnsupported", err)
	}
	r.info = got
}

// session checks a session to the cluster under test.
func (r *run) session(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx := r.ctx(t)
	s, err := r.p.Open(ctx, r.h.Ref)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r.identity(t, s)
	r.reaches(ctx, t, s)
	if err = s.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Errorf("a second Close: %v", err)
	}

	again, err := r.p.Open(ctx, r.h.Ref)
	if err != nil {
		t.Fatalf("a second Open: %v", err)
	}
	if again.Cluster().ID != r.info.ID {
		t.Errorf("the ID changed between sessions: %q, then %q", r.info.ID, again.Cluster().ID)
	}
	if err = again.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}
}

// identity checks that the session names the cluster under test and agrees
// with Ensure about layering.
func (r *run) identity(t *testing.T, s cluster.Session) {
	t.Helper()
	var es engine.Session = s
	if c := es.Cluster(); c.Provider != r.p.Name() || c.Name != r.h.Ref.Name || c.ID != r.info.ID {
		t.Errorf("Cluster() = %+v, want provider %q, name %q, ID %q", c, r.p.Name(), r.h.Ref.Name, r.info.ID)
	}
	layered := r.info.Capabilities.Layered
	host, hasHost := s.Host()
	if s.Capabilities().Layered != layered || hasHost != layered || (hasHost && host == nil) ||
		(s.Names() != nil) != layered {
		t.Errorf("layered %v: the session's capabilities, Host (%v) and Names (%v) disagree", layered, hasHost, s.Names())
	}
}

// reaches checks that the session is of the kind the driver says and
// reaches what it connects to: a Kubernetes API server over verified TLS,
// or a Docker API.
func (r *run) reaches(ctx context.Context, t *testing.T, s cluster.Session) {
	t.Helper()
	want := cluster.SessionKindOf(r.h.Driver)
	if got := engine.KindOf(s); got != want {
		t.Fatalf("the session is of kind %q, but the driver says its sessions are %q", got, want)
	}
	switch want {
	case engine.SessionKubernetes:
		reachesKubernetes(ctx, t, s)
	case engine.SessionDocker:
		reachesDocker(ctx, t, s)
	default:
		t.Errorf("the driver names session kind %q, which the suite does not know", want)
	}
}

// reachesDocker checks a docker session: its endpoint answers the Docker
// API's ping, and it is not a Kubernetes cluster.
func reachesDocker(ctx context.Context, t *testing.T, s cluster.Session) {
	t.Helper()
	ds, ok := s.(engine.DockerSession)
	if !ok {
		t.Fatal("a session of kind docker is not an engine.DockerSession")
	}
	ep, err := ds.Docker(ctx)
	if err != nil {
		t.Fatalf("Docker: %v", err)
	}
	if ep.Host == "" {
		t.Fatal("Docker returned no host")
	}
	c, err := dockerapi.New(ep)
	if err != nil {
		t.Fatalf("the session's endpoint %q: %v", ep.Host, err)
	}
	defer c.Close()
	if err = c.Ping(ctx); err != nil {
		t.Errorf("the session does not reach the Docker API at %s: %v", ep.Host, err)
	}
	if _, err = s.Kubeconfig(ctx); !errors.Is(err, engine.ErrNotKubernetes) {
		t.Errorf("Kubeconfig on a docker session = %v, want engine.ErrNotKubernetes", err)
	}
}

// reachesKubernetes checks that the session reaches the API server over
// verified TLS.
func reachesKubernetes(ctx context.Context, t *testing.T, s cluster.Session) {
	t.Helper()
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		t.Fatalf("RESTConfig: %v", err)
	}
	if cfg.Insecure || !strings.HasPrefix(cfg.Host, "https://") {
		t.Errorf("the session does not verify TLS: insecure %v, host %s", cfg.Insecure, cfg.Host)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = kube.Discovery().ServerVersion(); err != nil {
		t.Errorf("the session does not reach the API server: %v", err)
	}
}

// describe checks Describe of the cluster under test.
func (r *run) describe(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	d, err := r.p.Describe(r.ctx(t), r.h.Ref)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if d.Info.ID != r.info.ID || d.Server == "" || d.Version == "" || len(d.Nodes) == 0 {
		t.Errorf("Describe = %+v: want the same ID, a server, a version and nodes", d)
	}
	for _, n := range d.Nodes {
		if n.Name == "" || !slices.IsSorted(n.Roles) {
			t.Errorf("node %+v: want a name and sorted roles", n)
		}
	}
}

// unowned checks that a cluster the caller does not own is neither deleted
// nor, by a provider that marks what it creates, adopted.
func (r *run) unowned(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	if r.h.Unowned.Name == "" {
		t.Skip("the harness names no unowned cluster")
	}
	ctx := r.ctx(t)
	before, err := r.p.Lookup(ctx, r.h.Unowned)
	if err != nil {
		t.Fatalf("Lookup of the unowned cluster: %v", err)
	}
	if before.Owner != "" && before.Owner == r.h.Settings.Owner {
		t.Fatalf("the harness's unowned cluster carries the suite's owner %q", before.Owner)
	}
	if err = r.p.Delete(ctx, r.h.Unowned); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Delete of an unowned cluster: %v, want ErrNotOwned", err)
	}
	if r.creates {
		if _, err = r.p.Ensure(ctx, cluster.Request{Ref: r.h.Unowned}); !errors.Is(err, cluster.ErrNotOwned) {
			t.Errorf("Ensure of an unowned cluster without Adopt: %v, want ErrNotOwned", err)
		}
	}
	after, err := r.p.Lookup(ctx, r.h.Unowned)
	if err != nil || after.ID != before.ID || after.Owner != before.Owner {
		t.Errorf("the unowned cluster changed: %+v, %v; it was %+v", after, err, before)
	}
}

// grants checks workload identity: refused where the cluster offers none,
// idempotent where it does.
func (r *run) grants(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx, ref := r.ctx(t), r.h.Ref
	if r.info.Capabilities.WorkloadIdentity == nil {
		g := cluster.Grant{Namespace: "default", ServiceAccount: "default", Role: suiteName}
		if _, err := r.p.Grants(ctx, ref); !errors.Is(err, cluster.ErrUnsupported) {
			t.Errorf("Grants without workload identity: %v, want ErrUnsupported", err)
		}
		if err := r.p.Grant(ctx, ref, g); !errors.Is(err, cluster.ErrUnsupported) {
			t.Errorf("Grant without workload identity: %v, want ErrUnsupported", err)
		}
		if err := r.p.Revoke(ctx, ref, g); !errors.Is(err, cluster.ErrUnsupported) {
			t.Errorf("Revoke without workload identity: %v, want ErrUnsupported", err)
		}
		return
	}
	if r.h.Grant == (cluster.Grant{}) {
		t.Skip("the harness names no grant")
	}
	has := func() bool {
		gs, err := r.p.Grants(ctx, ref)
		if err != nil {
			t.Fatalf("Grants: %v", err)
		}
		return slices.Contains(gs, r.h.Grant)
	}
	for range 2 {
		if err := r.p.Grant(ctx, ref, r.h.Grant); err != nil {
			t.Fatalf("Grant: %v", err)
		}
	}
	if !has() {
		t.Error("Grants does not list the grant made")
	}
	for range 2 {
		if err := r.p.Revoke(ctx, ref, r.h.Grant); err != nil {
			t.Fatalf("Revoke: %v", err)
		}
	}
	if has() {
		t.Error("Grants lists the grant revoked")
	}
}

// delete removes the cluster the suite made, or checks that one it did not
// make is refused.
func (r *run) delete(t *testing.T) { //nolint:thelper // a step: its own lines are where it fails
	ctx := r.ctx(t)
	if !r.creates {
		if err := r.p.Delete(ctx, r.h.Ref); !errors.Is(err, cluster.ErrNotOwned) {
			t.Errorf("Delete of a cluster the provider did not make: %v, want ErrNotOwned", err)
		}
		if _, err := r.p.Lookup(ctx, r.h.Ref); err != nil {
			t.Errorf("the cluster is gone after a refused Delete: %v", err)
		}
		return
	}
	if err := r.p.Delete(ctx, r.h.Ref); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := r.p.Lookup(ctx, r.h.Ref); !errors.Is(err, cluster.ErrNotFound) {
		t.Errorf("Lookup after Delete: %v, want ErrNotFound", err)
	}
	if err := r.p.Delete(ctx, r.h.Ref); err != nil {
		t.Errorf("a second Delete: %v, want nil", err)
	}
}
