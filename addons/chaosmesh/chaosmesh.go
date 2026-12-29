// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package chaosmesh is an add-on that installs a pinned Chaos Mesh from its
// vendored chart, rendered locally and applied with [cluster.OwnerLabel]: no
// helm binary and no chart repository at run time. Install is idempotent;
// Uninstall removes only what it applied.
//
// Its chaos daemon runs on the nodes, so on a layered cluster it is installed
// on the host. When the daemon cannot start, Install returns the cause read
// from the pods' states and events, a [*DaemonError], not a timeout.
//
// The chart generates its webhook and daemon certificates when it is
// rendered, so Install leaves a ready install of the same version as it is
// rather than re-applying it with new ones. Chaos Mesh's resource
// definitions are cluster-wide, so a cluster holds one install; one another
// owner made is refused.
//
// It is its own Go module, because rendering the chart needs the Helm SDK.
package chaosmesh

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/chart"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/apply"
)

// vendored holds the upstream chart archive, byte for byte (sha256
// c0662f5bb277e6b77049486b500fd0ea5017637af5641738ffc108b0c6972028, as the
// chart repository's index lists it). It is not mutable state: an embed.FS
// is read-only.
//
//go:embed charts/chaos-mesh-2.8.10.tgz
var vendored embed.FS

// Version returns the pinned Chaos Mesh version.
func Version() string { return "2.8.10" }

const (
	release    = "chaos-mesh"
	controller = "chaos-controller-manager"
	daemon     = "chaos-daemon"
	// probeCRD is one of the definitions the chart installs; whoever owns
	// it owns the cluster's Chaos Mesh.
	probeCRD = "podchaos.chaos-mesh.org"
)

// Options configure the install.
type Options struct {
	// Owner marks what the add-on creates ([cluster.OwnerLabel]).
	// Required.
	Owner string `yaml:"-"`
	// Namespace holds Chaos Mesh. Empty means "chaos-mesh".
	Namespace string `yaml:"namespace"`
	// SocketPath is the container runtime's socket on the nodes. Empty
	// means containerd's own, "/run/containerd/containerd.sock". The daemon
	// mounts its directory and connects only when it injects a fault, so a
	// path with no socket in it is found then, not by Install.
	SocketPath string `yaml:"socketPath"`
	// Nodes limits the chaos daemon to these nodes. Empty means every
	// node.
	Nodes []string `yaml:"nodes"`
	// Timeout bounds how long Install waits for Chaos Mesh. Zero means ten
	// minutes.
	Timeout time.Duration `yaml:"timeout"`
	// Placement is where Chaos Mesh goes on a layered cluster: "host"
	// (empty means it), where the nodes are, or "cluster", the layered
	// cluster itself, so a client of it sees Chaos Mesh's resources and
	// selects its own pods. On a plain cluster both are that cluster.
	Placement string `yaml:"placement"`
}

// Placements.
const (
	PlacementHost    = "host"
	PlacementCluster = "cluster"
)

func (o Options) withDefaults() Options {
	if o.Namespace == "" {
		o.Namespace = release
	}
	if o.SocketPath == "" {
		o.SocketPath = "/run/containerd/containerd.sock"
	}
	if o.Placement == "" {
		o.Placement = PlacementHost
	}
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Minute
	}
	return o
}

func (o Options) check() error {
	if o.Owner == "" {
		return cluster.ErrNoOwner
	}
	var problems []string
	if errs := validation.IsDNS1123Label(o.Namespace); len(errs) > 0 {
		problems = append(problems, fmt.Sprintf("namespace %q: %s", o.Namespace, strings.Join(errs, "; ")))
	}
	if !path.IsAbs(o.SocketPath) || path.Clean(o.SocketPath) != o.SocketPath {
		problems = append(problems, fmt.Sprintf("socket path %q is not a clean absolute path", o.SocketPath))
	}
	if slices.Contains(o.Nodes, "") {
		problems = append(problems, "an empty node name")
	}
	if o.Timeout < 0 {
		problems = append(problems, "a negative timeout")
	}
	if o.Placement != PlacementHost && o.Placement != PlacementCluster {
		problems = append(
			problems,
			fmt.Sprintf("placement %q is neither %q nor %q", o.Placement, PlacementHost, PlacementCluster),
		)
	}
	if problems != nil {
		return &cluster.OptionsError{Provider: release, Problems: problems}
	}
	return nil
}

// DaemonError is the cause when the chaos daemon cannot start on a node.
type DaemonError struct {
	// Err is the wait's own error when the cause was read as it ran out,
	// or nil.
	Err error
	// Pod and Node say where; Node is empty when no node took the daemon.
	Pod, Node string
	// Reason and Message are the cause as the pod's state or events give
	// it.
	Reason, Message string
}

func (e *DaemonError) Error() string {
	where := "on no node"
	if e.Node != "" {
		where = "on node " + e.Node
	}
	return fmt.Sprintf("chaos-mesh: the chaos daemon cannot start %s: %s: %s", where, e.Reason, e.Message)
}

func (e *DaemonError) Unwrap() error { return e.Err }

// New returns the add-on.
func New(o Options) addon.Addon {
	return &mesh{
		opts:     o.withDefaults(),
		client:   apply.For,
		now:      time.Now,
		interval: 3 * time.Second,
		grace:    45 * time.Second,
	}
}

type mesh struct {
	client func(context.Context, cluster.Session) (*apply.Client, error)
	now    func() time.Time
	opts   Options
	// interval is how often Install looks; grace how long a daemon cause
	// must last before Install gives up on it, since a pod can fail
	// briefly while its Secrets appear.
	interval, grace time.Duration
}

func (*mesh) Name() string { return release }

func (m *mesh) labels() map[string]string { return apply.Labels(m.opts.Owner, release) }

// target is where the add-on goes: the host when the cluster is layered,
// since that is where the nodes are, unless the placement is the cluster.
func (m *mesh) target(s cluster.Session) cluster.Session {
	if m.opts.Placement == PlacementCluster {
		return s
	}
	if h, ok := s.Host(); ok {
		return h
	}
	return s
}

// values are this package's overrides of the chart's values.
func (m *mesh) values() map[string]any {
	d := map[string]any{
		"runtime":    "containerd",
		"socketPath": m.opts.SocketPath,
	}
	if len(m.opts.Nodes) > 0 {
		d["affinity"] = map[string]any{"nodeAffinity": map[string]any{
			"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{
				"nodeSelectorTerms": []any{map[string]any{"matchExpressions": []any{map[string]any{
					"key": "kubernetes.io/hostname", "operator": "In", "values": toAny(m.opts.Nodes),
				}}}},
			},
		}}
	}
	return map[string]any{
		"images":            map[string]any{"registry": "ghcr.io", "tag": "v" + Version()},
		"enableProfiling":   false,
		"controllerManager": map[string]any{"replicaCount": 1, "targetNamespace": m.opts.Namespace},
		"chaosDaemon":       d,
		"dashboard":         map[string]any{"create": false},
	}
}

func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// render renders the vendored chart. Webhook configurations go last, so
// they are applied after what serves them and removed before it.
func (m *mesh) render(ctx context.Context) ([]*unstructured.Unstructured, error) {
	f, err := vendored.Open("charts/chaos-mesh-" + Version() + ".tgz")
	if err != nil {
		return nil, fmt.Errorf("chaos-mesh: the vendored chart: %w", err)
	}
	defer func() { _ = f.Close() }()
	sub, err := chart.FromArchive(f)
	if err != nil {
		return nil, fmt.Errorf("chaos-mesh: the vendored chart: %w", err)
	}
	objs, err := chart.Render(ctx, sub, chart.Release{Name: release, Namespace: m.opts.Namespace}, m.values())
	if err != nil {
		return nil, fmt.Errorf("chaos-mesh: %w", err)
	}
	webhook := func(o *unstructured.Unstructured) bool { return strings.HasSuffix(o.GetKind(), "WebhookConfiguration") }
	slices.SortStableFunc(objs, func(a, b *unstructured.Unstructured) int {
		switch wa, wb := webhook(a), webhook(b); {
		case wa == wb:
			return 0
		case wa:
			return 1
		default:
			return -1
		}
	})
	return objs, nil
}

// all is the namespace when the add-on makes it, then the chart's objects,
// each namespaced one in the add-on's namespace unless the chart named one.
func (m *mesh) all(ctx context.Context, c *apply.Client) ([]*unstructured.Unstructured, error) {
	nsObj, err := apply.Namespace(ctx, c.Kube, m.opts.Namespace, m.labels())
	if err != nil {
		return nil, fmt.Errorf("chaos-mesh: %w", err)
	}
	objs, err := m.render(ctx)
	if err != nil {
		return nil, err
	}
	for _, o := range objs {
		if o.GetNamespace() != "" {
			continue
		}
		gvk := o.GroupVersionKind()
		mapping, merr := c.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if meta.IsNoMatchError(merr) {
			continue
		}
		if merr != nil {
			return nil, fmt.Errorf("chaos-mesh: %s %s: %w", o.GetKind(), o.GetName(), merr)
		}
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			o.SetNamespace(m.opts.Namespace)
		}
	}
	for _, o := range objs {
		if o.GetKind() == "Deployment" && o.GetName() == controller {
			a := o.GetAnnotations()
			if a == nil {
				a = map[string]string{}
			}
			a[valuesAnnotation] = m.valuesHash()
			o.SetAnnotations(a)
		}
	}
	return append(nsObj, objs...), nil
}

// Install applies Chaos Mesh on the target cluster and waits until it is
// ready, or until the daemon's failure has a cause.
func (m *mesh) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := m.opts.check(); err != nil {
		return nil, err
	}
	c, err := m.client(ctx, m.target(s))
	if err != nil {
		return nil, err
	}
	st, err := m.status(ctx, c.Kube)
	if err != nil {
		return nil, err
	}
	if st.Installed && st.Ready && st.Version == Version() && m.current(ctx, c.Kube) {
		return st, nil
	}
	if serr := settle(ctx, c, m.opts); serr != nil {
		return nil, serr
	}
	if ferr := m.refuseForeign(ctx, c); ferr != nil {
		return nil, ferr
	}
	objs, err := m.all(ctx, c)
	if err != nil {
		return nil, err
	}
	if err = c.Apply(ctx, objs, m.labels()); err != nil {
		return nil, fmt.Errorf("chaos-mesh: %w", err)
	}
	return m.wait(ctx, c.Kube)
}

// wait polls until Chaos Mesh is ready. A daemon cause that lasts the
// grace period ends it; one still present when the time runs out is
// returned in place of the timeout.
func (m *mesh) wait(ctx context.Context, kube kubernetes.Interface) (*addon.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, m.opts.Timeout)
	defer cancel()
	var (
		st    *addon.Status
		last  *DaemonError
		since time.Time
	)
	err := apply.Poll(ctx, m.interval, func(ctx context.Context) (bool, error) {
		var serr error
		if st, serr = m.status(ctx, kube); serr != nil || st.Ready {
			return st != nil && st.Ready, serr
		}
		cause, cerr := m.daemonCause(ctx, kube)
		switch {
		case cerr != nil:
			return false, cerr
		case cause == nil:
			last, since = nil, time.Time{}
		case last == nil:
			last, since = cause, m.now()
		default:
			last = cause
		}
		if last != nil && m.now().Sub(since) >= m.grace {
			return false, last
		}
		return false, nil
	})
	var de *DaemonError
	switch {
	case err == nil:
		return st, nil
	case errors.As(err, &de):
		return nil, de
	case last != nil && ctx.Err() != nil:
		last.Err = err
		return nil, last
	}
	return nil, fmt.Errorf("chaos-mesh: waiting for Chaos Mesh: %w", err)
}

// failing are the container waiting reasons that mean the daemon will not
// start by itself.
func failing() []string {
	return []string{
		"CrashLoopBackOff", "CreateContainerError", "CreateContainerConfigError",
		"ErrImagePull", "ImagePullBackOff", "InvalidImageName", "RunContainerError",
	}
}

// warnings are the event reasons that do.
func warnings() []string {
	return []string{"FailedMount", "FailedCreatePodSandBox", "FailedScheduling", "Failed"}
}

// daemonCause reads why the daemon is not running, or nil when nothing says
// it is failing.
func (m *mesh) daemonCause(ctx context.Context, kube kubernetes.Interface) (*DaemonError, error) {
	ds, err := kube.AppsV1().DaemonSets(m.opts.Namespace).Get(ctx, daemon, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("chaos-mesh: %w", err)
	}
	if ds.Status.ObservedGeneration >= ds.Generation && ds.Generation > 0 && ds.Status.DesiredNumberScheduled == 0 {
		return &DaemonError{Reason: "NoNodes", Message: "no node matches the daemon's node selection"}, nil
	}
	pods, err := kube.CoreV1().Pods(m.opts.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/component=" + daemon + ",app.kubernetes.io/instance=" + release,
	})
	if err != nil {
		return nil, fmt.Errorf("chaos-mesh: %w", err)
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if cause := m.podCause(ctx, kube, p); cause != nil {
			return cause, nil
		}
	}
	return nil, nil
}

func (m *mesh) podCause(ctx context.Context, kube kubernetes.Interface, p *corev1.Pod) *DaemonError {
	for _, cs := range p.Status.ContainerStatuses {
		w := cs.State.Waiting
		if w == nil || !slices.Contains(failing(), w.Reason) {
			continue
		}
		msg := w.Message
		if t := cs.LastTerminationState.Terminated; t != nil {
			msg = fmt.Sprintf("exited %d (%s)", t.ExitCode, t.Reason)
			if tail := m.lastLog(ctx, kube, p.Name, cs.Name); tail != "" {
				msg += ": " + tail
			}
		}
		return &DaemonError{Pod: p.Name, Node: p.Spec.NodeName, Reason: w.Reason, Message: msg}
	}
	events, err := kube.CoreV1().Events(p.Namespace).List(ctx, metav1.ListOptions{
		FieldSelector: "involvedObject.kind=Pod,involvedObject.name=" + p.Name + ",type=Warning",
	})
	if err != nil {
		return nil
	}
	var latest *corev1.Event
	for i := range events.Items {
		e := &events.Items[i]
		if e.InvolvedObject.Name != p.Name || e.Type != corev1.EventTypeWarning || !slices.Contains(warnings(), e.Reason) {
			continue
		}
		if latest == nil || e.LastTimestamp.After(latest.LastTimestamp.Time) {
			latest = e
		}
	}
	if latest == nil {
		return nil
	}
	return &DaemonError{Pod: p.Name, Node: p.Spec.NodeName, Reason: latest.Reason, Message: latest.Message}
}

// lastLog is the last line the container's previous run wrote, or "".
func (*mesh) lastLog(ctx context.Context, kube kubernetes.Interface, pod, container string) string {
	tail := int64(1)
	raw, err := kube.CoreV1().
		Pods("").
		GetLogs(pod, &corev1.PodLogOptions{Container: container, Previous: true, TailLines: &tail}).
		DoRaw(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func crdResource() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"}
}

// refuseForeign refuses to take over a Chaos Mesh another owner, or no one,
// made.
func (m *mesh) refuseForeign(ctx context.Context, c *apply.Client) error {
	notOwned := func(ref string, labels map[string]string) error {
		return &cluster.NotOwnedError{Provider: release, Ref: cluster.Ref{Name: ref}, Owner: labels[cluster.OwnerLabel()]}
	}
	crd, err := c.Dyn.Resource(crdResource()).Get(ctx, probeCRD, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("chaos-mesh: %w", err)
	case !apply.Carries(crd.GetLabels(), m.labels()):
		return notOwned(probeCRD, crd.GetLabels())
	}
	d, err := c.Kube.AppsV1().Deployments(m.opts.Namespace).Get(ctx, controller, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return fmt.Errorf("chaos-mesh: %w", err)
	case !apply.Carries(d.Labels, m.labels()):
		return notOwned(m.opts.Namespace+"/"+controller, d.Labels)
	}
	return nil
}

// Status reports Chaos Mesh. It is read-only.
func (m *mesh) Status(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := m.opts.check(); err != nil {
		return nil, err
	}
	c, err := m.client(ctx, m.target(s))
	if err != nil {
		return nil, err
	}
	return m.status(ctx, c.Kube)
}

func (m *mesh) status(ctx context.Context, kube kubernetes.Interface) (*addon.Status, error) {
	d, err := kube.AppsV1().Deployments(m.opts.Namespace).Get(ctx, controller, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return &addon.Status{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("chaos-mesh: %w", err)
	}
	if !apply.Carries(d.Labels, m.labels()) {
		return &addon.Status{}, nil
	}
	st := &addon.Status{Installed: true, Version: imageVersion(d), Ready: apply.Ready(d)}
	ds, err := kube.AppsV1().DaemonSets(m.opts.Namespace).Get(ctx, daemon, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
		st.Ready = false
	case err != nil:
		return nil, fmt.Errorf("chaos-mesh: %w", err)
	default:
		st.Ready = st.Ready && daemonReady(ds)
	}
	return st, nil
}

// imageVersion is the controller image's tag without its "v".
func imageVersion(d *appsv1.Deployment) string {
	for _, c := range d.Spec.Template.Spec.Containers {
		if _, tag, ok := strings.Cut(path.Base(c.Image), ":"); ok {
			return strings.TrimPrefix(tag, "v")
		}
	}
	return ""
}

func daemonReady(ds *appsv1.DaemonSet) bool {
	s := ds.Status
	return s.ObservedGeneration >= ds.Generation && s.DesiredNumberScheduled > 0 &&
		s.NumberReady == s.DesiredNumberScheduled && s.UpdatedNumberScheduled == s.DesiredNumberScheduled
}

// Uninstall removes what Install applied, and only while it carries this
// owner's labels.
func (m *mesh) Uninstall(ctx context.Context, s cluster.Session) error {
	if err := m.opts.check(); err != nil {
		return err
	}
	c, err := m.client(ctx, m.target(s))
	if err != nil {
		return err
	}
	objs, err := m.all(ctx, c)
	if err != nil {
		return err
	}
	if err = c.Remove(ctx, objs, m.labels()); err != nil {
		return fmt.Errorf("chaos-mesh: %w", err)
	}
	return nil
}

// settle waits, within the install's timeout, while the add-on's
// namespace is still being deleted by an earlier Uninstall.
func settle(ctx context.Context, c *apply.Client, o Options) error {
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	if err := apply.Settled(ctx, c.Kube, o.Namespace, 2*time.Second); err != nil {
		return fmt.Errorf("chaos-mesh: waiting for namespace %s to be deleted: %w", o.Namespace, err)
	}
	return nil
}

// valuesAnnotation marks the controller with a hash of the values it was
// rendered from, so a ready install made with other options is re-applied.
const valuesAnnotation = "cluster-providers/values"

func (m *mesh) valuesHash() string {
	b, err := json.Marshal(m.values())
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// current reports whether the controller was rendered from this install's
// values.
func (m *mesh) current(ctx context.Context, kube kubernetes.Interface) bool {
	d, err := kube.AppsV1().Deployments(m.opts.Namespace).Get(ctx, controller, metav1.GetOptions{})
	return err == nil && d.Annotations[valuesAnnotation] == m.valuesHash()
}
