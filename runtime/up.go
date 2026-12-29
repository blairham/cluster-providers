// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package runtime

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/blairham/stack-spec/backends"
	"github.com/blairham/stack-spec/engine"
	"go.yaml.in/yaml/v3"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin"
)

// Backend is what [Runtime.Up] brings up.
type Backend struct {
	// Resolved is the backend, resolved by stack-spec with any overrides
	// applied. Required.
	Resolved *backends.Resolved
	// Name is the environment's cluster: the cluster itself, or the
	// vcluster when the backend layers one. Required.
	Name string
	// Host is the host cluster's name when the backend layers a vcluster.
	// Empty means Name: one host per environment. Name a shared host to
	// layer many environments' vclusters on one cluster.
	Host string
	// Addons are installed on the environment's cluster, in order. Nil
	// means the resolved backend's add-ons (Resolved.Addons, from its
	// addons: lists, --addon and overrides); a caller that does not use
	// backends files gives its own here.
	Addons []AddonChoice
	// Adopt lets Ensure take a cluster that exists without the owner mark,
	// and mark it.
	Adopt bool
}

// AddonChoice is one add-on and its options.
type AddonChoice struct {
	// Name is the add-on's name: compiled in, or cluster/addon/<name>.
	Name string
	// Options are the add-on's options as YAML, decoded strictly against
	// the add-on's options type. Empty means its defaults. Ignored when
	// Value is set.
	Options []byte
	// Value is the add-on's options already decoded: a value of its
	// driver's options type, as stack-spec's Resolved.Addons carries.
	Value any
}

// AddonChoices returns the add-ons of a resolved backend, in order, with
// their decoded options.
func AddonChoices(r *backends.Resolved) []AddonChoice {
	if r == nil || len(r.Addons) == 0 {
		return nil
	}
	out := make([]AddonChoice, len(r.Addons))
	for i, a := range r.Addons {
		out[i] = AddonChoice{Name: a.Name, Value: a.Options}
	}
	return out
}

// Env is a backend brought up: the session to its cluster and what its
// add-ons offer. Close it when done; Down tears it down.
type Env struct {
	Session  cluster.Session
	provider cluster.Provider
	host     cluster.Provider
	Info     *cluster.Info
	HostInfo *cluster.Info
	Outputs  map[string]*addon.Outputs
	// Addons is the status each add-on's Install returned, by add-on name:
	// its version and where it is reached inside the cluster. Nil when no
	// add-on was installed.
	Addons map[string]*addon.Status
	// Installed names, in install order, the add-ons this Up installed:
	// those whose Status, read just before Install, said they were not on
	// the cluster yet. An add-on that was already there, or whose Status
	// could not be read, is not in it, and [Down.UninstallInstalled]
	// leaves it alone.
	Installed []string
	progress  cluster.ProgressFunc
	ref       cluster.Ref
	hostRef   cluster.Ref
	addons    []addon.Addon
	// installed are the add-ons named in Installed, in the same order.
	installed []addon.Addon
	// attached is an Env from Attach, whose Down removes nothing.
	attached bool
}

// Attached says whether e came from [Runtime.Attach]: its cluster existed
// before, and Down never removes anything from it.
func (e *Env) Attached() bool { return e.attached }

// Down says what [Env.Down] removes.
type Down struct {
	// Uninstall removes the add-ons, last installed first.
	Uninstall bool
	// UninstallInstalled removes only the add-ons this Up installed
	// ([Env.Installed]), last first, and never one that was on the cluster
	// before. Uninstall, when set too, wins.
	UninstallInstalled bool
	// Delete deletes the environment's cluster (the vcluster, when there is
	// one). DeleteHost also deletes the host cluster; leave it off for a
	// shared host.
	Delete     bool
	DeleteHost bool
}

// Up brings b up: it opens the backend's provider, ensures the cluster,
// layers and ensures the vcluster when the backend asks for one, opens a
// session and installs the add-ons. Nothing that exists without the owner
// mark is taken unless b.Adopt is set. On failure, what was created stays
// for a later Up or Down; the error says where it stopped.
func (rt *Runtime) Up(ctx context.Context, b Backend) (*Env, error) {
	if b.Resolved == nil {
		return nil, errors.New("runtime: no resolved backend")
	}
	if b.Name == "" {
		return nil, errors.New("runtime: no environment name")
	}
	if rt.o.Progress != nil {
		ctx = cluster.WithProgress(ctx, rt.o.Progress)
	}
	e := &Env{ref: cluster.Ref{Name: b.Name}, progress: rt.o.Progress}
	if err := rt.cluster(ctx, b, e); err != nil {
		_ = e.Close() //nolint:errcheck // bringing it up failed already; that error is the one to report
		return nil, err
	}
	if err := rt.install(ctx, b, e); err != nil {
		_ = e.Close() //nolint:errcheck // installing failed already; that error is the one to report
		return nil, err
	}
	return e, nil
}

// Attach opens a session to b's cluster, which must already exist: the
// provider looks it up (and, for a layered backend, the host and the
// vcluster) and never creates anything, and no add-on is installed. A
// missing cluster is the provider's [cluster.ErrNotFound]. b.Addons and
// b.Adopt are ignored. The Env's Down removes nothing: Uninstall, Delete
// and DeleteHost are refused with an error, and the session is closed.
func (rt *Runtime) Attach(ctx context.Context, b Backend) (*Env, error) {
	if b.Resolved == nil {
		return nil, errors.New("runtime: no resolved backend")
	}
	if b.Name == "" {
		return nil, errors.New("runtime: no environment name")
	}
	if rt.o.Progress != nil {
		ctx = cluster.WithProgress(ctx, rt.o.Progress)
	}
	e := &Env{ref: cluster.Ref{Name: b.Name}, progress: rt.o.Progress, attached: true}
	if err := rt.cluster(ctx, b, e); err != nil {
		_ = e.Close() //nolint:errcheck // attaching failed already; that error is the one to report
		return nil, err
	}
	return e, nil
}

// ensure ensures ref on p, or for an attached Env only looks it up.
func (e *Env) ensure(ctx context.Context, p cluster.Provider, ref cluster.Ref, adopt bool) (*cluster.Info, error) {
	if e.attached {
		return p.Lookup(ctx, ref)
	}
	return p.Ensure(ctx, cluster.Request{Ref: ref, Adopt: adopt})
}

// cluster opens the provider and the vcluster layer, ensures (or, attaching,
// looks up) both and opens the session.
func (rt *Runtime) cluster(ctx context.Context, b Backend, e *Env) error {
	r := b.Resolved
	s := rt.Settings()
	name := r.Provider.Value
	d, err := rt.Provider(ctx, name)
	if err != nil {
		return err
	}
	if k := cluster.SessionKindOf(d); r.VCluster.Value && k != engine.SessionKubernetes {
		return fmt.Errorf("runtime: the vcluster layer needs a kubernetes host, but provider %q makes %s sessions", name, k)
	}
	p, err := rt.providers.Open(ctx, name, r.ProviderOptions.Value, s)
	if err != nil {
		return fmt.Errorf("opening %s: %w", name, err)
	}
	e.provider = p
	if r.VCluster.Value {
		e.host, e.provider = p, nil
		e.hostRef = cluster.Ref{Name: b.Host}
		if e.hostRef.Name == "" {
			e.hostRef.Name = b.Name
		}
		if e.HostInfo, err = e.ensure(ctx, e.host, e.hostRef, b.Adopt); err != nil {
			return fmt.Errorf("host cluster %q on %s: %w", e.hostRef.Name, name, err)
		}
		layer := cluster.VClusterLayer()
		if _, err = rt.Provider(ctx, layer); err != nil {
			return err
		}
		e.provider, err = rt.providers.OpenOn(ctx, layer, e.host, e.hostRef, r.VClusterOptions.Value, s)
		if err != nil {
			return fmt.Errorf("opening %s on %s: %w", layer, name, err)
		}
	}
	if e.Info, err = e.ensure(ctx, e.provider, e.ref, b.Adopt); err != nil {
		return fmt.Errorf("cluster %q on %s: %w", b.Name, e.provider.Name(), err)
	}
	if e.Session, err = e.provider.Open(ctx, e.ref); err != nil {
		return fmt.Errorf("opening a session to %q: %w", b.Name, err)
	}
	return nil
}

// install opens and installs every add-on, then collects their outputs.
func (rt *Runtime) install(ctx context.Context, b Backend, e *Env) error {
	choices := b.Addons
	if choices == nil {
		choices = AddonChoices(b.Resolved)
	}
	if k := engine.KindOf(e.Session); len(choices) > 0 && k != engine.SessionKubernetes {
		return fmt.Errorf("runtime: add-on %q needs a kubernetes cluster, but provider %q makes %s sessions",
			choices[0].Name, e.Session.Cluster().Provider, k)
	}
	for _, c := range choices {
		a, err := rt.openAddon(ctx, c)
		if err != nil {
			return err
		}
		e.addons = append(e.addons, a)
		before, serr := a.Status(ctx, e.Session)
		found := serr != nil || (before != nil && before.Installed)
		st, err := a.Install(ctx, e.Session)
		if err != nil {
			return fmt.Errorf("installing %s: %w", c.Name, err)
		}
		if !found {
			e.Installed = append(e.Installed, c.Name)
			e.installed = append(e.installed, a)
		}
		if e.Addons == nil {
			e.Addons = map[string]*addon.Status{}
		}
		e.Addons[c.Name] = st
		if o, ok := a.(addon.Outputter); ok {
			out, err := o.Outputs(ctx)
			if err != nil {
				return fmt.Errorf("outputs of %s: %w", c.Name, err)
			}
			if e.Outputs == nil {
				e.Outputs = map[string]*addon.Outputs{}
			}
			e.Outputs[c.Name] = out
		}
	}
	return nil
}

// openAddon opens one add-on with its options decoded.
func (rt *Runtime) openAddon(ctx context.Context, c AddonChoice) (addon.Addon, error) {
	d, err := rt.Addon(ctx, c.Name)
	if err != nil {
		return nil, err
	}
	opts, err := addonOptions(d, c)
	if err != nil {
		return nil, err
	}
	a, err := rt.addons.Open(ctx, c.Name, opts, rt.Settings())
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", c.Name, err)
	}
	return a, nil
}

// addonOptions decodes c's options into a new value of d's options type.
func addonOptions(d addon.Driver, c AddonChoice) (any, error) {
	if c.Value != nil {
		// Already decoded by stack-spec; the registry checks its type.
		return c.Value, nil
	}
	v := d.Options()
	empty := len(bytes.TrimSpace(c.Options)) == 0
	switch {
	case v == nil && empty:
		return nil, nil //nolint:nilnil // an add-on that takes no options is given none
	case v == nil:
		return nil, &cluster.OptionsError{Provider: c.Name, Problems: []string{"takes no options"}}
	case empty:
		return v, nil
	}
	if raw, ok := v.(*plugin.RawOptions); ok {
		if err := raw.Set(c.Options); err != nil {
			return nil, fmt.Errorf("%s options: %w", c.Name, err)
		}
		return raw, nil
	}
	dec := yaml.NewDecoder(bytes.NewReader(c.Options))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return nil, &cluster.OptionsError{Provider: c.Name, Problems: []string{err.Error()}}
	}
	return v, nil
}

// Down removes what d names, then closes the environment. It is safe to
// call after a failed step: it does what it can and reports every failure.
func (e *Env) Down(ctx context.Context, d Down) error {
	if e.progress != nil {
		ctx = cluster.WithProgress(ctx, e.progress)
	}
	if e.attached && (d.Uninstall || d.UninstallInstalled || d.Delete || d.DeleteHost) {
		return errors.Join(
			fmt.Errorf("runtime: %q was attached, not brought up: Down removes nothing from it", e.ref.Name),
			e.Close(),
		)
	}
	var errs []error
	remove := e.addons
	if !d.Uninstall {
		remove = nil
		if d.UninstallInstalled {
			remove = e.installed
		}
	}
	if e.Session != nil {
		for i := len(remove) - 1; i >= 0; i-- {
			if err := remove[i].Uninstall(ctx, e.Session); err != nil {
				errs = append(errs, fmt.Errorf("uninstalling %s: %w", remove[i].Name(), err))
			}
		}
	}
	if e.Session != nil {
		errs = append(errs, e.Session.Close())
		e.Session = nil
	}
	if d.Delete && e.provider != nil {
		if err := e.provider.Delete(ctx, e.ref); err != nil {
			errs = append(errs, fmt.Errorf("deleting %q: %w", e.ref.Name, err))
		}
	}
	if d.DeleteHost && e.host != nil {
		if err := e.host.Delete(ctx, e.hostRef); err != nil {
			errs = append(errs, fmt.Errorf("deleting host %q: %w", e.hostRef.Name, err))
		}
	}
	errs = append(errs, e.Close())
	return errors.Join(errs...)
}

// Close closes the session and the providers, removing nothing.
func (e *Env) Close() error {
	var errs []error
	if e.Session != nil {
		errs = append(errs, e.Session.Close())
		e.Session = nil
	}
	for _, p := range []cluster.Provider{e.provider, e.host} {
		if c, ok := p.(io.Closer); ok {
			errs = append(errs, c.Close())
		}
	}
	e.provider, e.host = nil, nil
	return errors.Join(errs...)
}
