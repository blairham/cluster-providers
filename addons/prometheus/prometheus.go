// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package prometheus is an add-on: one pinned Prometheus server, in memory,
// that scrapes every kubelet's cAdvisor metrics through the API server, so
// container CPU and memory can be read for any workload on the cluster.
//
// On a layered cluster the server runs on the host, where the kubelets are,
// and its endpoint names the host Service; with [Options.Relay] it names a
// relay in the layered cluster instead.
package prometheus

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/apply"
)

// Version returns the pinned Prometheus version.
func Version() string { return "v3.17.0" }

// image is Version, pinned by digest.
const image = "docker.io/prom/prometheus:v3.17.0@sha256:a6f2ddb4d32d78318cb4b13444db5bc15121785be19b74599ae1067a9a20761c"

const (
	name = "prometheus"
	port = 9090
)

// Options configure the add-on.
type Options struct {
	// Owner marks what the add-on creates ([cluster.OwnerLabel]).
	// Required.
	Owner string `yaml:"-"`
	// Namespace holds the server. Empty means "prometheus".
	Namespace string `yaml:"namespace"`
	// ScrapeInterval is how often the kubelets are scraped. Zero means
	// five seconds.
	ScrapeInterval time.Duration `yaml:"scrapeInterval"`
	// Timeout bounds how long Install waits for the server. Zero means
	// five minutes.
	Timeout time.Duration `yaml:"timeout"`
	// Relay, on a layered cluster, also runs a relay in the layered
	// cluster: a Service of the same namespace and name whose pod forwards
	// to the host's server. Its endpoint then names the relay, which a
	// client of the layered cluster can port-forward to; the layered
	// cluster's API can neither proxy nor forward to a host Service. It
	// changes nothing on a plain cluster.
	Relay bool `yaml:"relay"`
}

// Name returns the name the add-on registers under.
func Name() string { return name }

// Driver returns the add-on's driver: its options are [Options], and the
// owner is the settings' owner.
func Driver() addon.Driver { return driver{} }

type driver struct{}

func (driver) Name() string { return name }
func (driver) Options() any { return &Options{} }

func (driver) Open(_ context.Context, options any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, ok := options.(*Options)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: name,
			Problems: []string{fmt.Sprintf("options are %T, want *Options", options)},
		}
	}
	opts := *o
	opts.Owner = s.Owner
	return New(opts), nil
}

// New returns the add-on.
func New(o Options) addon.Addon {
	if o.Namespace == "" {
		o.Namespace = name
	}
	if o.ScrapeInterval == 0 {
		o.ScrapeInterval = 5 * time.Second
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	return &prom{opts: o, client: apply.For}
}

type prom struct {
	client func(context.Context, cluster.Session) (*apply.Client, error)
	opts   Options
}

func (*prom) Name() string { return name }

func (p *prom) check() error {
	if p.opts.Owner == "" {
		return cluster.ErrNoOwner
	}
	if p.opts.ScrapeInterval < time.Second {
		return fmt.Errorf("prometheus: scrape interval %s is under a second", p.opts.ScrapeInterval)
	}
	return nil
}

// target is where the server runs: the host of a layered cluster.
func target(s cluster.Session) cluster.Session {
	if h, ok := s.Host(); ok {
		return h
	}
	return s
}

// relayed reports whether s gets a relay: a layered cluster, with Relay.
func (p *prom) relayed(s cluster.Session) bool {
	if !p.opts.Relay || s == nil {
		return false
	}
	_, ok := s.Host()
	return ok
}

func (p *prom) labels() map[string]string { return apply.Labels(p.opts.Owner, name) }

// clusterName names the cluster-scoped objects, so two owners' servers on
// one cluster do not collide.
func (p *prom) clusterName() string { return "cluster-providers-prometheus-" + p.opts.Namespace }

// configTemplate scrapes every kubelet's cAdvisor through the API server
// proxy, with the pod's own ServiceAccount; %s is the scrape interval.
const configTemplate = `global:
  scrape_interval: %s
scrape_configs:
- job_name: cadvisor
  scheme: https
  authorization:
    credentials_file: /var/run/secrets/kubernetes.io/serviceaccount/token
  tls_config:
    ca_file: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt
  kubernetes_sd_configs:
  - role: node
  relabel_configs:
  - target_label: __address__
    replacement: kubernetes.default.svc:443
  - source_labels: [__meta_kubernetes_node_name]
    regex: (.+)
    target_label: __metrics_path__
    replacement: /api/v1/nodes/$1/proxy/metrics/cadvisor
  - source_labels: [__meta_kubernetes_node_name]
    target_label: node
`

// portName names the server's port everywhere.
const portName = "web"

func selector() map[string]string { return map[string]string{"app.kubernetes.io/name": name} }

func (p *prom) objects() ([]*unstructured.Unstructured, error) {
	ns := p.opts.Namespace
	meta := func(n string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: n, Namespace: ns} }
	return apply.Objects(
		&corev1.ServiceAccount{TypeMeta: tm("v1", "ServiceAccount"), ObjectMeta: meta(name)},
		&rbacv1.ClusterRole{
			TypeMeta:   tm("rbac.authorization.k8s.io/v1", "ClusterRole"),
			ObjectMeta: metav1.ObjectMeta{Name: p.clusterName()},
			Rules: []rbacv1.PolicyRule{
				{APIGroups: []string{""}, Resources: []string{"nodes"}, Verbs: []string{"get", "list", "watch"}},
				{APIGroups: []string{""}, Resources: []string{"nodes/proxy", "nodes/metrics"}, Verbs: []string{"get"}},
			},
		},
		&rbacv1.ClusterRoleBinding{
			TypeMeta:   tm("rbac.authorization.k8s.io/v1", "ClusterRoleBinding"),
			ObjectMeta: metav1.ObjectMeta{Name: p.clusterName()},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: p.clusterName()},
			Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: name, Namespace: ns}},
		},
		&corev1.ConfigMap{
			TypeMeta:   tm("v1", "ConfigMap"),
			ObjectMeta: meta(name),
			Data:       map[string]string{"prometheus.yml": fmt.Sprintf(configTemplate, p.opts.ScrapeInterval)},
		},
		p.deployment(),
		&corev1.Service{
			TypeMeta:   tm("v1", "Service"),
			ObjectMeta: meta(name),
			Spec: corev1.ServiceSpec{
				Selector: selector(),
				Ports:    []corev1.ServicePort{{Name: portName, Port: port, TargetPort: intstr.FromInt32(port)}},
			},
		},
	)
}

func (p *prom) deployment() *appsv1.Deployment {
	memory := resource.MustParse("256Mi")
	replicas := int32(1)
	container := corev1.Container{
		Name:  name,
		Image: image,
		Args: []string{
			"--config.file=/etc/prometheus/prometheus.yml",
			"--storage.tsdb.path=/prometheus",
			"--storage.tsdb.retention.time=2h",
		},
		Ports: []corev1.ContainerPort{{Name: portName, ContainerPort: port}},
		ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{Path: "/-/ready", Port: intstr.FromInt32(port)},
		}},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "config", MountPath: "/etc/prometheus"},
			{Name: "data", MountPath: "/prometheus"},
		},
	}
	return &appsv1.Deployment{
		TypeMeta: tm("apps/v1", "Deployment"),
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: p.opts.Namespace,
			Labels: map[string]string{"app.kubernetes.io/version": Version()},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: selector()},
			Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: selector()},
				Spec: corev1.PodSpec{
					ServiceAccountName: name,
					Containers:         []corev1.Container{container},
					Volumes: []corev1.Volume{
						{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
							LocalObjectReference: corev1.LocalObjectReference{Name: name},
						}}},
						{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{
							Medium: corev1.StorageMediumMemory, SizeLimit: &memory,
						}}},
					},
				},
			},
		},
	}
}

func tm(apiVersion, kind string) metav1.TypeMeta {
	return metav1.TypeMeta{APIVersion: apiVersion, Kind: kind}
}

// Install applies the server on the target cluster and waits for it to be
// ready.
func (p *prom) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	c, err := p.client(ctx, target(s))
	if err != nil {
		return nil, err
	}
	objs, err := p.all(ctx, c)
	if err != nil {
		return nil, err
	}
	if serr := settle(ctx, c, p.opts); serr != nil {
		return nil, serr
	}
	if ferr := p.refuseForeign(ctx, c); ferr != nil {
		return nil, ferr
	}
	if err = c.Apply(ctx, objs, p.labels()); err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, p.opts.Timeout)
	defer cancel()
	var st *addon.Status
	err = apply.Poll(ctx, 2*time.Second, func(ctx context.Context) (bool, error) {
		var serr error
		st, serr = p.status(ctx, c)
		return st != nil && st.Ready, serr
	})
	if err != nil {
		return nil, fmt.Errorf("prometheus: waiting for the server: %w", err)
	}
	if p.relayed(s) {
		return p.installRelay(ctx, c, s, st)
	}
	return st, nil
}

// installRelay applies the relay in the layered cluster, aimed at the host
// Service's cluster IP (pods of a layered cluster run on the host), and
// waits for it.
func (p *prom) installRelay(
	ctx context.Context,
	host *apply.Client,
	s cluster.Session,
	st *addon.Status,
) (*addon.Status, error) {
	svc, err := host.Kube.CoreV1().Services(p.opts.Namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("prometheus: reading the host's Service: %w", err)
	}
	if svc.Spec.ClusterIP == "" || svc.Spec.ClusterIP == corev1.ClusterIPNone {
		return nil, fmt.Errorf("prometheus: the host's Service %s/%s has no cluster IP to relay to", p.opts.Namespace, name)
	}
	c, err := p.client(ctx, s)
	if err != nil {
		return nil, err
	}
	objs, err := p.relayAll(ctx, c, net.JoinHostPort(svc.Spec.ClusterIP, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	if err = c.Apply(ctx, objs, p.labels()); err != nil {
		return nil, fmt.Errorf("prometheus: the relay: %w", err)
	}
	err = apply.Poll(ctx, 2*time.Second, func(ctx context.Context) (bool, error) {
		ok, rerr := p.relayReady(ctx, c)
		return ok, rerr
	})
	if err != nil {
		return nil, fmt.Errorf("prometheus: waiting for the relay: %w", err)
	}
	return st, nil
}

// relayName names the relay's Deployment; its Service is the server's name.
const relayName = name + "-relay"

// relayImage is socat, pinned by digest.
const relayImage = "docker.io/alpine/socat:1.8.0.3@sha256:beb4a68d9e4fe6b0f21ea774a0fde6c31f580dde6368939ed70100c5385b015e"

func relaySelector() map[string]string { return map[string]string{"app.kubernetes.io/name": relayName} }

// relayObjects are the relay's Deployment, forwarding to to (host:port),
// and its Service, at the server's namespace, name and port.
func (p *prom) relayObjects(to string) ([]*unstructured.Unstructured, error) {
	replicas := int32(1)
	meta := func(n string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: n, Namespace: p.opts.Namespace} }
	return apply.Objects(
		&appsv1.Deployment{
			TypeMeta:   tm("apps/v1", "Deployment"),
			ObjectMeta: meta(relayName),
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: relaySelector()},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: relaySelector()},
					Spec: corev1.PodSpec{Containers: []corev1.Container{{
						Name:  "relay",
						Image: relayImage,
						Args:  []string{"TCP-LISTEN:" + strconv.Itoa(port) + ",fork,reuseaddr", "TCP:" + to},
						Ports: []corev1.ContainerPort{{Name: portName, ContainerPort: port}},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString(portName)}},
							PeriodSeconds: 2,
						},
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("16Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU: resource.MustParse("200m"), corev1.ResourceMemory: resource.MustParse("64Mi"),
							},
						},
					}}},
				},
			},
		},
		&corev1.Service{
			TypeMeta:   tm("v1", "Service"),
			ObjectMeta: meta(name),
			Spec: corev1.ServiceSpec{
				Selector: relaySelector(),
				Ports:    []corev1.ServicePort{{Name: portName, Port: port, TargetPort: intstr.FromString(portName)}},
			},
		},
	)
}

// relayAll is relayObjects after the namespace when the relay makes it.
func (p *prom) relayAll(ctx context.Context, c *apply.Client, to string) ([]*unstructured.Unstructured, error) {
	nsObj, err := apply.Namespace(ctx, c.Kube, p.opts.Namespace, p.labels())
	if err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	objs, err := p.relayObjects(to)
	if err != nil {
		return nil, err
	}
	return append(nsObj, objs...), nil
}

// relayReady reports whether this owner's relay is available.
func (p *prom) relayReady(ctx context.Context, c *apply.Client) (bool, error) {
	d, err := c.Kube.AppsV1().Deployments(p.opts.Namespace).Get(ctx, relayName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("prometheus: %w", err)
	}
	return apply.Carries(d.Labels, p.labels()) && apply.Ready(d), nil
}

// refuseForeign refuses to take over a server another owner, or no one,
// made in the namespace.
func (p *prom) refuseForeign(ctx context.Context, c *apply.Client) error {
	d, err := c.Kube.AppsV1().Deployments(p.opts.Namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("prometheus: %w", err)
	}
	if !apply.Carries(d.Labels, p.labels()) {
		return &cluster.NotOwnedError{
			Provider: name,
			Ref:      cluster.Ref{Name: p.opts.Namespace + "/" + name},
			Owner:    d.Labels[cluster.OwnerLabel()],
		}
	}
	return nil
}

// Status reports the server. It is read-only.
func (p *prom) Status(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	c, err := p.client(ctx, target(s))
	if err != nil {
		return nil, err
	}
	st, err := p.status(ctx, c)
	if err != nil || !p.relayed(s) || !st.Ready {
		return st, err
	}
	// The server is ready; the endpoint is usable only once the relay is.
	rc, err := p.client(ctx, s)
	if err != nil {
		return nil, err
	}
	ok, err := p.relayReady(ctx, rc)
	if err != nil {
		return nil, err
	}
	st.Ready = ok
	return st, nil
}

func (p *prom) status(ctx context.Context, c *apply.Client) (*addon.Status, error) {
	d, err := c.Kube.AppsV1().Deployments(p.opts.Namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return &addon.Status{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	if !apply.Carries(d.Labels, p.labels()) {
		return &addon.Status{}, nil
	}
	return &addon.Status{
		Version:   d.Labels["app.kubernetes.io/version"],
		Installed: true,
		Ready:     apply.Ready(d),
		Endpoints: []addon.Endpoint{{Name: portName, Namespace: p.opts.Namespace, Service: name, Port: port}},
	}, nil
}

// Uninstall removes what Install applied, and only while it carries this
// owner's labels.
func (p *prom) Uninstall(ctx context.Context, s cluster.Session) error {
	if err := p.check(); err != nil {
		return err
	}
	if p.relayed(s) {
		rc, err := p.client(ctx, s)
		if err != nil {
			return err
		}
		objs, err := p.relayAll(ctx, rc, "")
		if err != nil {
			return err
		}
		if err = rc.Remove(ctx, objs, p.labels()); err != nil {
			return fmt.Errorf("prometheus: the relay: %w", err)
		}
	}
	c, err := p.client(ctx, target(s))
	if err != nil {
		return err
	}
	objs, err := p.all(ctx, c)
	if err != nil {
		return err
	}
	if err = c.Remove(ctx, objs, p.labels()); err != nil {
		return fmt.Errorf("prometheus: %w", err)
	}
	return nil
}

// QueryPath returns the API server proxy path of the server's query API,
// for a client of the target cluster; the query is its "query" parameter.
func QueryPath(o Options) string {
	ns := o.Namespace
	if ns == "" {
		ns = name
	}
	return "/api/v1/namespaces/" + ns + "/services/" + name + ":" + strconv.Itoa(port) + "/proxy/api/v1/query"
}

// all is objects, after the namespace when the add-on makes it: a
// namespace that exists without this owner's labels is used, never
// labeled or deleted.
func (p *prom) all(ctx context.Context, c *apply.Client) ([]*unstructured.Unstructured, error) {
	nsObj, err := apply.Namespace(ctx, c.Kube, p.opts.Namespace, p.labels())
	if err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	objs, err := p.objects()
	if err != nil {
		return nil, err
	}
	return append(nsObj, objs...), nil
}

// settle waits, within the install's timeout, while the add-on's
// namespace is still being deleted by an earlier Uninstall.
func settle(ctx context.Context, c *apply.Client, o Options) error {
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	if err := apply.Settled(ctx, c.Kube, o.Namespace, 2*time.Second); err != nil {
		return fmt.Errorf("prometheus: waiting for namespace %s to be deleted: %w", o.Namespace, err)
	}
	return nil
}
