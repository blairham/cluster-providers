// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package vcluster is the layered provider: a virtual cluster inside a
// namespace of any other provider's cluster. Its sessions report the host's
// session and a name map from virtual objects to the host objects that run
// them, and its grants are the host's, made for the host's twin of the
// workload's ServiceAccount.
//
// The upstream chart (vcluster [ChartVersion], with the open source control
// plane image) is vendored, pinned and rendered locally; only the overrides
// are this package's. No Helm release is recorded. Every object it creates
// on the host carries [cluster.OwnerLabel], and Delete removes the
// namespace, and the cluster-scoped objects it made, only when they do.
//
// The API server is reached through an [Exposure]: a port-forward by
// default, the host's own LoadBalancer, a slot from a pool, or a fixed node
// port the caller fronts at an address of its own. Whichever it
// is, TLS is verified against the virtual cluster's own CA, read from the
// host; skip-verify is never a fallback.
//
// A virtual cluster's ID is its host namespace's UID, so Lookup reads only
// the host.
//
// It is its own Go module, because rendering the chart needs the Helm SDK.
package vcluster

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/blairham/stack-spec/engine"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/cluster-providers/chart"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/session"
)

// Name returns the provider's name: "vcluster".
func Name() string { return "vcluster" }

// ChartVersion returns the vendored chart's version.
func ChartVersion() string { return "0.38.1" }

// vendored holds the upstream chart archive, byte for byte (sha256
// 9c6b478352e5a259a2b47f49f9b496402892454b8ef29e909fe5af000e79246a). An
// embed.FS is read-only.
//
//go:embed charts/vcluster-0.38.1.tgz
var vendored embed.FS

// The labels on every host object the provider makes.
const instanceLabel = "app.kubernetes.io/instance"

// controlPlaneImage is the open source build; the chart defaults to the
// commercial one.
const controlPlaneImage = "loft-sh/vcluster-oss"

// Options configure the virtual clusters the provider makes.
type Options struct {
	// Exposure reaches the API server. Nil means [PortForward].
	Exposure Exposure
	// NamespacePrefix prefixes the host namespace of each virtual cluster,
	// "<prefix><name>". Empty means "vcluster-".
	NamespacePrefix string
	// Namespace, when set, is the exact host namespace of the virtual
	// cluster, whatever its name, in place of NamespacePrefix: one virtual
	// cluster per provider, such as one that already exists in a known
	// namespace and is adopted ([cluster.Request.Adopt]). Setting both is
	// an error.
	Namespace string
	// Timeout bounds how long Ensure waits for a new virtual cluster to
	// run. Zero means five minutes.
	Timeout time.Duration
	// Values are chart values merged over this package's, a map at a time,
	// so a caller can add policies, quotas or integrations. The API
	// server's Service and certificate names (the exposure's), the open
	// source image and ServiceAccount syncing are this package's and are
	// kept. A virtual cluster this caller owns is applied again when its
	// values change.
	Values map[string]any
}

// New returns a provider that makes virtual clusters on the cluster hostRef
// of host. A [cluster.Ref] names the virtual cluster. The host provider is
// used read-only, except to grant roles: New never creates the host cluster.
// Settings need an owner.
func New(host cluster.Provider, hostRef cluster.Ref, o Options, s cluster.Settings) (cluster.Provider, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	if host == nil {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: []string{"no host provider"}}
	}
	if o.Namespace != "" && o.NamespacePrefix != "" {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: []string{
			"namespace and namespacePrefix are both set: choose one",
		}}
	}
	if o.Exposure == nil {
		o.Exposure = PortForward()
	}
	if o.NamespacePrefix == "" && o.Namespace == "" {
		o.NamespacePrefix = "vcluster-"
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	return &provider{host: host, hostRef: hostRef, opts: o, settings: s, clients: realClients}, nil
}

type provider struct {
	host     cluster.Provider
	opts     Options
	clients  func(ctx context.Context, host cluster.Session) (*hostClient, error)
	hostRef  cluster.Ref
	settings cluster.Settings
}

func (*provider) Name() string { return Name() }

func (p *provider) instance(ref cluster.Ref) Instance {
	ns := p.opts.Namespace
	if ns == "" {
		ns = p.opts.NamespacePrefix + ref.Name
	}
	return Instance{Name: ref.Name, Namespace: ns, Service: ref.Name}
}

func checkName(ref cluster.Ref) error {
	if ref.Name == "" {
		return &cluster.OptionsError{Provider: Name(), Problems: []string{"a virtual cluster needs a name"}}
	}
	return nil
}

// hostSession opens the host; the caller closes it.
func (p *provider) hostSession(ctx context.Context) (cluster.Session, *hostClient, error) {
	hs, err := p.host.Open(ctx, p.hostRef)
	if err != nil {
		return nil, nil, fmt.Errorf("vcluster: opening the host: %w", err)
	}
	hc, err := p.clients(ctx, hs)
	if err != nil {
		_ = hs.Close()
		return nil, nil, err
	}
	return hs, hc, nil
}

// info reads the virtual cluster's namespace on the host.
func (p *provider) info(
	ctx context.Context,
	hs cluster.Session,
	hc *hostClient,
	ref cluster.Ref,
) (*cluster.Info, error) {
	vc := p.instance(ref)
	ns, err := hc.kube.CoreV1().Namespaces().Get(ctx, vc.Namespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, &cluster.NotFoundError{Provider: Name(), Ref: ref}
	}
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: reading its host namespace: %w", ref.Name, err)
	}
	hostCl := hs.Cluster()
	return &cluster.Info{
		Host: &cluster.Info{
			Ref:          p.hostRef,
			Provider:     hostCl.Provider,
			ID:           hostCl.ID,
			Capabilities: hs.Capabilities(),
		},
		Ref:          ref,
		Provider:     Name(),
		ID:           string(ns.UID),
		Owner:        ns.Labels[cluster.OwnerLabel()],
		Capabilities: cluster.Capabilities{Layered: true},
	}, nil
}

// settle waits for the virtual cluster's host namespace to be gone when it
// is being deleted; any other state is left to Ensure.
func (p *provider) settle(ctx context.Context, hc *hostClient, ref cluster.Ref) error {
	vc := p.instance(ref)
	ns, err := hc.kube.CoreV1().Namespaces().Get(ctx, vc.Namespace, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("vcluster %s: reading its host namespace: %w", ref.Name, err)
	}
	if ns.DeletionTimestamp == nil {
		return nil
	}
	if err = hc.namespaceGone(ctx, vc.Namespace); err != nil {
		return fmt.Errorf("vcluster %s: waiting for its host namespace, being deleted, to be gone: %w", ref.Name, err)
	}
	return nil
}

// Lookup reports a virtual cluster from its host namespace. It changes
// nothing.
func (p *provider) Lookup(ctx context.Context, ref cluster.Ref) (*cluster.Info, error) {
	if err := checkName(ref); err != nil {
		return nil, err
	}
	hs, hc, err := p.hostSession(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = hs.Close() }()
	return p.info(ctx, hs, hc, ref)
}

// Ensure installs the virtual cluster and waits for it to run, or returns
// it when this caller owns it. A namespace this caller does not own is
// refused unless req.Adopt, which relabels it and then applies it as an
// owned virtual cluster whose values have changed, so it is reached through
// this provider's exposure.
func (p *provider) Ensure(ctx context.Context, req cluster.Request) (*cluster.Info, error) {
	if err := checkName(req.Ref); err != nil {
		return nil, err
	}
	hs, hc, err := p.hostSession(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = hs.Close() }()

	// A namespace still being deleted (an earlier Delete that did not wait,
	// or was interrupted) is a cluster on its way out: wait it out, then
	// create a new one.
	if serr := p.settle(ctx, hc, req.Ref); serr != nil {
		return nil, serr
	}
	info, err := p.info(ctx, hs, hc, req.Ref)
	switch {
	case err == nil && info.Owner == p.settings.Owner:
		return p.update(ctx, hs, hc, req.Ref, info)
	case err == nil && !req.Adopt:
		return nil, &cluster.NotOwnedError{Provider: Name(), Ref: req.Ref, Owner: info.Owner}
	case err == nil:
		if info, err = p.adopt(ctx, hs, hc, req.Ref); err != nil {
			return nil, err
		}
		return p.update(ctx, hs, hc, req.Ref, info)
	case !errors.Is(err, cluster.ErrNotFound):
		return nil, err
	}

	vc := p.instance(req.Ref)
	if _, err = hc.kube.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name: vc.Namespace, Labels: p.labels(vc),
	}}, metav1.CreateOptions{}); err != nil {
		return nil, fmt.Errorf("vcluster %s: creating its host namespace: %w", vc.Name, err)
	}
	if ierr := p.install(ctx, hs, hc, vc); ierr != nil {
		return nil, ierr
	}
	info, err = p.info(ctx, hs, hc, req.Ref)
	if err != nil {
		return nil, err
	}
	info.Created = true
	return info, nil
}

// install renders the chart for vc with the exposure's plan, applies it,
// records the values it was applied with on the host namespace, and waits
// for the virtual cluster to run.
func (p *provider) install(ctx context.Context, hs cluster.Session, hc *hostClient, vc Instance) error {
	plan, err := p.opts.Exposure.Prepare(ctx, hs, vc)
	if err != nil {
		return fmt.Errorf("vcluster %s: %s: %w", vc.Name, p.opts.Exposure.Name(), err)
	}
	objs, err := p.render(ctx, vc, plan)
	if err != nil {
		return err
	}
	for _, o := range objs {
		if err = hc.apply(ctx, o); err != nil {
			return fmt.Errorf("vcluster %s: applying %s %s: %w", vc.Name, o.GetKind(), o.GetName(), err)
		}
	}
	if err := p.recordValues(ctx, hc, vc, plan); err != nil {
		return err
	}
	return p.waitReady(ctx, hc, vc)
}

// update applies an owned virtual cluster again when the values it would
// be installed with are not the ones its host namespace records.
func (p *provider) update(
	ctx context.Context, hs cluster.Session, hc *hostClient, ref cluster.Ref, info *cluster.Info,
) (*cluster.Info, error) {
	vc := p.instance(ref)
	ns, err := hc.kube.CoreV1().Namespaces().Get(ctx, vc.Namespace, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: %w", ref.Name, err)
	}
	plan, err := p.opts.Exposure.Prepare(ctx, hs, vc)
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: %s: %w", vc.Name, p.opts.Exposure.Name(), err)
	}
	want, err := valuesHash(p.values(plan))
	if err != nil {
		return nil, err
	}
	if ns.Annotations[valuesAnnotation] == want {
		return info, nil
	}
	if err := p.install(ctx, hs, hc, vc); err != nil {
		return nil, err
	}
	return p.info(ctx, hs, hc, ref)
}

// valuesAnnotation on the host namespace is the hash of the values the
// virtual cluster was last applied with.
const valuesAnnotation = "cluster-providers.blairham.github.io/vcluster-values"

func (p *provider) recordValues(ctx context.Context, hc *hostClient, vc Instance, plan *Plan) error {
	h, err := valuesHash(p.values(plan))
	if err != nil {
		return err
	}
	ns, err := hc.kube.CoreV1().Namespaces().Get(ctx, vc.Namespace, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("vcluster %s: %w", vc.Name, err)
	}
	if ns.Annotations == nil {
		ns.Annotations = map[string]string{}
	}
	ns.Annotations[valuesAnnotation] = h
	if _, err = hc.kube.CoreV1().Namespaces().Update(ctx, ns, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("vcluster %s: recording its values: %w", vc.Name, err)
	}
	return nil
}

func valuesHash(v map[string]any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("vcluster: its values: %w", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func (p *provider) adopt(
	ctx context.Context,
	hs cluster.Session,
	hc *hostClient,
	ref cluster.Ref,
) (*cluster.Info, error) {
	vc := p.instance(ref)
	ns, err := hc.kube.CoreV1().Namespaces().Get(ctx, vc.Namespace, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: adopting: %w", ref.Name, err)
	}
	if ns.Labels == nil {
		ns.Labels = map[string]string{}
	}
	maps(ns.Labels, p.labels(vc))
	if _, err = hc.kube.CoreV1().Namespaces().Update(ctx, ns, metav1.UpdateOptions{}); err != nil {
		return nil, fmt.Errorf("vcluster %s: adopting: %w", ref.Name, err)
	}
	return p.info(ctx, hs, hc, ref)
}

func maps(dst, src map[string]string) {
	for k, v := range src {
		dst[k] = v
	}
}

func (p *provider) labels(vc Instance) map[string]string {
	return map[string]string{cluster.OwnerLabel(): p.settings.Owner, instanceLabel: vc.Namespace}
}

// render renders the vendored chart for vc, labels every object, and puts
// it in vc's namespace unless the chart named one.
func (p *provider) render(ctx context.Context, vc Instance, plan *Plan) ([]*unstructured.Unstructured, error) {
	f, err := vendored.Open("charts/vcluster-" + ChartVersion() + ".tgz")
	if err != nil {
		return nil, fmt.Errorf("vcluster: the vendored chart: %w", err)
	}
	defer func() { _ = f.Close() }()
	sub, err := chart.FromArchive(f)
	if err != nil {
		return nil, fmt.Errorf("vcluster: the vendored chart: %w", err)
	}
	objs, err := chart.Render(ctx, sub, chart.Release{Name: vc.Name, Namespace: vc.Namespace}, p.values(plan))
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: %w", vc.Name, err)
	}
	for _, o := range objs {
		l := o.GetLabels()
		if l == nil {
			l = map[string]string{}
		}
		maps(l, p.labels(vc))
		o.SetLabels(l)
	}
	return objs, nil
}

// values are the chart values vc is installed with: the caller's merged
// over this package's, then the exposure's plan, which nothing overrides.
func (p *provider) values(plan *Plan) map[string]any {
	v := values(nil)
	merge(v, p.opts.Values)
	merge(v, values(plan))
	return v
}

// merge copies src into dst, merging maps key by key; anything else in src
// replaces what dst holds.
func merge(dst, src map[string]any) {
	for k, sv := range src {
		sm, sok := sv.(map[string]any)
		dm, dok := dst[k].(map[string]any)
		if sok && dok {
			merge(dm, sm)
			continue
		}
		if sok {
			c := map[string]any{}
			merge(c, sm)
			sv = c
		}
		dst[k] = sv
	}
}

// values are this package's overrides of the chart's values.
func values(plan *Plan) map[string]any {
	if plan == nil {
		plan = &Plan{}
	}
	serviceType := plan.ServiceType
	if serviceType == "" {
		serviceType = "ClusterIP"
	}
	service := map[string]any{"spec": map[string]any{"type": serviceType}}
	if plan.NodePort != 0 {
		service["httpsNodePort"] = plan.NodePort
	}
	sans := make([]any, 0, len(plan.SANs))
	for _, s := range plan.SANs {
		sans = append(sans, s)
	}
	return map[string]any{
		"controlPlane": map[string]any{
			"statefulSet": map[string]any{"image": map[string]any{"repository": controlPlaneImage}},
			"service":     service,
			"proxy":       map[string]any{"extraSANs": sans},
		},
		// Grants go to the host twin of a workload's ServiceAccount, so
		// each needs one of its own.
		"sync": map[string]any{"toHost": map[string]any{"serviceAccounts": map[string]any{"enabled": true}}},
	}
}

// kubeconfigSecret is where the control plane writes its kubeconfig.
func kubeconfigSecret(vc Instance) string { return "vc-" + vc.Name }

func (p *provider) waitReady(ctx context.Context, hc *hostClient, vc Instance) error {
	ctx, cancel := context.WithTimeout(ctx, p.opts.Timeout)
	defer cancel()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		ss, err := hc.kube.AppsV1().StatefulSets(vc.Namespace).Get(ctx, vc.Name, metav1.GetOptions{})
		if err == nil && ss.Status.ReadyReplicas > 0 {
			if _, err = hc.kube.CoreV1().Secrets(vc.Namespace).Get(ctx, kubeconfigSecret(vc), metav1.GetOptions{}); err == nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("vcluster %s: waiting for its control plane: %w", vc.Name, ctx.Err())
		case <-tick.C:
		}
	}
}

// Delete removes the virtual cluster when its namespace carries this
// caller's owner label: the exposure's claim, the cluster-scoped objects
// it made, then the namespace. A missing virtual cluster is not an error.
func (p *provider) Delete(ctx context.Context, ref cluster.Ref) error {
	if err := checkName(ref); err != nil {
		return err
	}
	hs, hc, err := p.hostSession(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = hs.Close() }()
	info, err := p.info(ctx, hs, hc, ref)
	if errors.Is(err, cluster.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Owner != p.settings.Owner {
		return &cluster.NotOwnedError{Provider: Name(), Ref: ref, Owner: info.Owner}
	}
	vc := p.instance(ref)
	if err = p.opts.Exposure.Release(ctx, hs, vc); err != nil {
		return fmt.Errorf("vcluster %s: %s: %w", ref.Name, p.opts.Exposure.Name(), err)
	}
	objs, err := p.render(ctx, vc, nil)
	if err != nil {
		return err
	}
	for _, o := range objs {
		if err = hc.removeClusterScoped(ctx, o, p.labels(vc)); err != nil {
			return fmt.Errorf("vcluster %s: deleting %s %s: %w", ref.Name, o.GetKind(), o.GetName(), err)
		}
	}
	err = hc.kube.CoreV1().Namespaces().Delete(ctx, vc.Namespace, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("vcluster %s: deleting its host namespace: %w", ref.Name, err)
	}
	// Deleted means gone: an Ensure of the same name right after must not
	// find the namespace still terminating and take it for a live cluster.
	if err = hc.namespaceGone(ctx, vc.Namespace); err != nil {
		return fmt.Errorf("vcluster %s: waiting for its host namespace to be deleted: %w", ref.Name, err)
	}
	return nil
}

// Open connects to a running virtual cluster through the exposure. The
// session owns the host session and the connection.
func (p *provider) Open(ctx context.Context, ref cluster.Ref) (_ cluster.Session, err error) {
	if err = checkName(ref); err != nil {
		return nil, err
	}
	hs, hc, err := p.hostSession(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = hs.Close()
		}
	}()
	info, err := p.info(ctx, hs, hc, ref)
	if err != nil {
		return nil, err
	}
	vc := p.instance(ref)
	sec, err := hc.kube.CoreV1().Secrets(vc.Namespace).Get(ctx, kubeconfigSecret(vc), metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: reading its kubeconfig: %w", ref.Name, err)
	}
	conn, err := p.opts.Exposure.Connect(ctx, hs, vc)
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: %s: %w", ref.Name, p.opts.Exposure.Name(), err)
	}
	kc, err := pointAt(sec.Data["config"], conn)
	if err != nil {
		if conn.Close != nil {
			_ = conn.Close()
		}
		return nil, fmt.Errorf("vcluster %s: %w", ref.Name, err)
	}
	opts := []session.Option{session.WithHost(hs, names{vc: vc})}
	if conn.Close != nil {
		opts = append(opts, session.WithCloser(conn.Close))
	}
	return session.New(engine.Cluster{Provider: Name(), Name: ref.Name, ID: info.ID}, kc, info.Capabilities, opts...), nil
}

// pointAt rewrites the control plane's kubeconfig to dial conn, verifying
// the server's certificate as conn.ServerName against the CA it carries.
func pointAt(kubeconfig []byte, conn *Connection) ([]byte, error) {
	if len(kubeconfig) == 0 {
		return nil, errors.New("its kubeconfig secret has no config")
	}
	cfg, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("its kubeconfig: %w", err)
	}
	if len(cfg.Clusters) == 0 {
		return nil, errors.New("its kubeconfig names no cluster")
	}
	for _, c := range cfg.Clusters {
		if c.InsecureSkipTLSVerify || len(c.CertificateAuthorityData) == 0 {
			return nil, errors.New("its kubeconfig does not carry the virtual cluster's CA")
		}
		c.Server = conn.Server
		c.TLSServerName = conn.ServerName
	}
	return clientcmd.Write(*cfg)
}

// Describe adds the server, version and nodes as the virtual cluster
// reports them, and the host namespace and exposure.
func (p *provider) Describe(ctx context.Context, ref cluster.Ref) (*cluster.Description, error) {
	s, err := p.Open(ctx, ref)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	info, err := p.Lookup(ctx, ref)
	if err != nil {
		return nil, err
	}
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		return nil, err
	}
	c, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: %w", ref.Name, err)
	}
	d := &cluster.Description{Info: *info, Server: cfg.Host}
	if v, verr := c.Discovery().ServerVersion(); verr == nil {
		d.Version = v.GitVersion
	}
	nodes, err := c.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("vcluster %s: listing nodes: %w", ref.Name, err)
	}
	for _, n := range nodes.Items {
		d.Nodes = append(d.Nodes, cluster.Node{Name: n.Name})
	}
	slices.SortFunc(d.Nodes, func(a, b cluster.Node) int { return strings.Compare(a.Name, b.Name) })
	d.Details = []cluster.Detail{
		{Name: "host namespace", Value: p.instance(ref).Namespace},
		{Name: "exposure", Value: p.opts.Exposure.Name()},
		{Name: "chart", Value: ChartVersion()},
	}
	return d, nil
}

// Grant grants g's role to the host twin of g's ServiceAccount.
func (p *provider) Grant(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	return p.host.Grant(ctx, p.hostRef, p.twin(ref, g))
}

// Revoke revokes g from the host twin of g's ServiceAccount.
func (p *provider) Revoke(ctx context.Context, ref cluster.Ref, g cluster.Grant) error {
	return p.host.Revoke(ctx, p.hostRef, p.twin(ref, g))
}

// Grants lists the host's grants to twins in the virtual cluster's host
// namespace, as the host names them.
func (p *provider) Grants(ctx context.Context, ref cluster.Ref) ([]cluster.Grant, error) {
	all, err := p.host.Grants(ctx, p.hostRef)
	if err != nil {
		return nil, err
	}
	ns := p.instance(ref).Namespace
	var out []cluster.Grant
	for _, g := range all {
		if g.Namespace == ns {
			out = append(out, g)
		}
	}
	return out, nil
}

func (p *provider) twin(ref cluster.Ref, g cluster.Grant) cluster.Grant {
	vc := p.instance(ref)
	return cluster.Grant{
		Namespace:      vc.Namespace,
		ServiceAccount: HostName(g.ServiceAccount, g.Namespace, vc.Name),
		Role:           g.Role,
	}
}

// HostName is the name the virtual cluster gives the host object for a
// namespaced object it syncs: "<name>-x-<namespace>-x-<vcluster>", or, over
// 63 characters, its first 52, a dash and the first 10 hex digits of the
// full name's SHA-256.
func HostName(name, namespace, vcluster string) string {
	full := name + "-x-" + namespace + "-x-" + vcluster
	if len(full) <= 63 {
		return full
	}
	sum := sha256.Sum256([]byte(full))
	return full[:52] + "-" + hex.EncodeToString(sum[:])[:10]
}

// names maps the virtual cluster's synced objects to their host objects.
type names struct{ vc Instance }

// synced are the resources the chart's defaults, plus ServiceAccounts,
// sync to the host.
func synced(o cluster.Object) bool {
	if o.Group != "" || o.Namespace == "" {
		return false
	}
	switch o.Resource {
	case "pods", "services", "endpoints", "persistentvolumeclaims", "configmaps", "secrets", "serviceaccounts":
		return true
	}
	return false
}

func (n names) HostObject(o cluster.Object) (cluster.Object, bool) {
	if !synced(o) {
		return cluster.Object{}, false
	}
	return cluster.Object{
		Resource:  o.Resource,
		Namespace: n.vc.Namespace,
		Name:      HostName(o.Name, o.Namespace, n.vc.Name),
	}, true
}
