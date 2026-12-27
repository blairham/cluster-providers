// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package standins is an add-on that runs local stand-ins for the backing
// services a workload expects to find outside the cluster: a Redis and a
// Kafka, each in-cluster, at a stable Service name, with optional TLS from
// the add-on's own CA and optional authentication.
//
// Its [Endpoints] are what a client needs to connect exactly as a workload in
// the cluster does: address, TLS settings and the CA, and credentials as
// Secret references, never values.
//
// Generated material (the CA, certificates and passwords) is made once, in
// Secrets, and kept across Installs; Uninstall removes it with everything
// else. The stand-ins run in the session's own cluster, layered or not:
// they are services its workloads call.
//
// The stand-ins are cloud-neutral by design. Giving them the names a cloud
// service would have is the job of a cloud-specific add-on bundle that
// builds on this one, never of this package.
package standins

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/apply"
)

const (
	addonName = "standins"
	// caSecret holds the CA's key; caCertSecret only its certificate, for
	// clients.
	caSecret     = "standins-ca"
	caCertSecret = "standins-ca-cert"
)

// Options say which stand-ins to run.
type Options struct {
	// Owner marks what the add-on creates ([cluster.OwnerLabel]).
	// Required.
	Owner string `yaml:"-"`
	// Namespace holds the stand-ins. Empty means "standins".
	Namespace string  `yaml:"namespace"`
	Redis     []Redis `yaml:"redis"`
	Kafka     []Kafka `yaml:"kafka"`
	// Timeout bounds how long Install waits for the stand-ins. Zero means
	// five minutes.
	Timeout time.Duration `yaml:"timeout"`
}

// Redis is one Redis stand-in.
type Redis struct {
	// Name is its Service's name.
	Name string `yaml:"name"`
	// TLS serves TLS only, with a certificate from the add-on's CA.
	TLS bool `yaml:"tls"`
	// Auth requires a password, kept in a Secret the add-on creates.
	Auth bool `yaml:"auth"`
}

// Kafka is one single-broker Kafka stand-in.
type Kafka struct {
	// Name is its Service's name.
	Name string `yaml:"name"`
	// TLS serves TLS only, with a certificate from the add-on's CA.
	TLS bool `yaml:"tls"`
	// SCRAM requires SASL/SCRAM-SHA-512, with users kept in a Secret.
	SCRAM bool `yaml:"scram"`
}

func (o Options) withDefaults() Options {
	if o.Namespace == "" {
		o.Namespace = addonName
	}
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	return o
}

func (o Options) check() error {
	if o.Owner == "" {
		return cluster.ErrNoOwner
	}
	var problems []string
	seen := map[string]bool{}
	name := func(kind, n string) {
		switch {
		case len(validation.IsDNS1035Label(n)) > 0:
			problems = append(problems, fmt.Sprintf("%s %q is not a valid Service name", kind, n))
		case seen[n]:
			problems = append(problems, fmt.Sprintf("%s %q: the name is taken", kind, n))
		}
		seen[n] = true
	}
	for _, r := range o.Redis {
		name("redis", r.Name)
	}
	for _, k := range o.Kafka {
		name("kafka", k.Name)
	}
	if problems != nil {
		return &cluster.OptionsError{Provider: addonName, Problems: problems}
	}
	return nil
}

// Name returns the name the add-on registers under.
func Name() string { return addonName }

// Driver returns the add-on's driver: its options are [Options], and the
// owner is the settings' owner.
func Driver() addon.Driver { return driver{} }

type driver struct{}

func (driver) Name() string { return addonName }
func (driver) Options() any { return &Options{} }

func (driver) Open(_ context.Context, options any, s cluster.Settings) (addon.Addon, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	o, ok := options.(*Options)
	if !ok || o == nil {
		return nil, &cluster.OptionsError{
			Provider: addonName,
			Problems: []string{fmt.Sprintf("options are %T, want *Options", options)},
		}
	}
	opts := *o
	opts.Owner = s.Owner
	return New(opts), nil
}

// New returns the add-on.
func New(o Options) addon.Addon {
	return &standins{opts: o.withDefaults(), client: apply.For, now: time.Now}
}

type standins struct {
	client func(context.Context, cluster.Session) (*apply.Client, error)
	now    func() time.Time
	opts   Options
}

func (*standins) Name() string { return addonName }

func (a *standins) labels() map[string]string { return apply.Labels(a.opts.Owner, addonName) }

func (a *standins) tls() bool {
	return slices.ContainsFunc(a.services(), func(s service) bool { return s.tls })
}

// hosts are the names a stand-in's certificate carries.
func hosts(name, ns string) []string {
	return []string{name + "." + ns + ".svc", name, name + "." + ns, name + "." + ns + ".svc.cluster.local"}
}

func tlsSecret(name string) string  { return name + "-tls" }
func authSecret(name string) string { return name + "-auth" }

// Install creates the stand-ins and their Secrets and waits until every
// one is ready.
func (a *standins) Install(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := a.opts.check(); err != nil {
		return nil, err
	}
	c, err := a.client(ctx, s)
	if err != nil {
		return nil, err
	}
	if serr := settle(ctx, c, a.opts); serr != nil {
		return nil, serr
	}
	nsObj, err := a.namespace(ctx, c.Kube)
	if err != nil {
		return nil, err
	}
	if nsObj != nil {
		if err = c.Apply(ctx, nsObj, a.labels()); err != nil {
			return nil, fmt.Errorf("standins: %w", err)
		}
	}
	if serr := a.secrets(ctx, c.Kube); serr != nil {
		return nil, serr
	}
	objs, err := a.objects()
	if err != nil {
		return nil, err
	}
	if err = c.Apply(ctx, objs, a.labels()); err != nil {
		return nil, fmt.Errorf("standins: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, a.opts.Timeout)
	defer cancel()
	var st *addon.Status
	err = apply.Poll(ctx, 2*time.Second, func(ctx context.Context) (bool, error) {
		var serr error
		st, serr = a.status(ctx, c.Kube)
		return st != nil && st.Ready, serr
	})
	if err != nil {
		return nil, fmt.Errorf("standins: waiting for the stand-ins: %w", err)
	}
	return st, nil
}

// namespace returns the Namespace object to apply and later remove, or nil
// when the namespace exists and is not this owner's: then it is used, never
// labeled or deleted.
func (a *standins) namespace(ctx context.Context, kube kubernetes.Interface) ([]*unstructured.Unstructured, error) {
	objs, err := apply.Namespace(ctx, kube, a.opts.Namespace, a.labels())
	if err != nil {
		return nil, fmt.Errorf("standins: %w", err)
	}
	return objs, nil
}

// ensureSecret creates the Secret from gen when it is missing and returns
// it; an existing Secret is kept, and one another owner made is refused.
func (a *standins) ensureSecret(
	ctx context.Context,
	kube kubernetes.Interface,
	name string,
	gen func() (map[string][]byte, error),
) (*corev1.Secret, error) {
	secrets := kube.CoreV1().Secrets(a.opts.Namespace)
	sec, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err == nil {
		if !apply.Carries(sec.Labels, a.labels()) {
			return nil, &cluster.NotOwnedError{
				Provider: addonName,
				Ref:      cluster.Ref{Name: a.opts.Namespace + "/" + name},
				Owner:    sec.Labels[cluster.OwnerLabel()],
			}
		}
		return sec, nil
	}
	if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("standins: secret %s: %w", name, err)
	}
	data, err := gen()
	if err != nil {
		return nil, fmt.Errorf("standins: secret %s: %w", name, err)
	}
	sec, err = secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: a.opts.Namespace, Labels: a.labels()},
		Data:       data,
	}, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return a.ensureSecret(ctx, kube, name, gen)
	}
	if err != nil {
		return nil, fmt.Errorf("standins: secret %s: %w", name, err)
	}
	return sec, nil
}

// service is one stand-in, of either kind, as the Secrets see it.
type service struct {
	name      string
	tls, auth bool
	// user is whether its credentials carry a username (Kafka's SCRAM).
	user bool
}

func (a *standins) services() []service {
	out := make([]service, 0, len(a.opts.Redis)+len(a.opts.Kafka))
	for _, r := range a.opts.Redis {
		out = append(out, service{name: r.Name, tls: r.TLS, auth: r.Auth})
	}
	for _, k := range a.opts.Kafka {
		out = append(out, service{name: k.Name, tls: k.TLS, auth: k.SCRAM, user: true})
	}
	return out
}

// caCrt is the key every Secret holding the CA certificate uses.
const caCrt = "ca.crt"

// secrets makes the CA, each TLS stand-in's certificate and each
// authenticated stand-in's credentials, once.
func (a *standins) secrets(ctx context.Context, kube kubernetes.Interface) error {
	var ca *corev1.Secret
	if a.tls() {
		var err error
		if ca, err = a.ensureSecret(ctx, kube, caSecret, func() (map[string][]byte, error) {
			cert, key, gerr := newCA(a.now())
			return map[string][]byte{caCrt: cert, "ca.key": key}, gerr
		}); err != nil {
			return err
		}
		if _, err = a.ensureSecret(ctx, kube, caCertSecret, func() (map[string][]byte, error) {
			return map[string][]byte{caCrt: ca.Data[caCrt]}, nil
		}); err != nil {
			return err
		}
	}
	for _, s := range a.services() {
		if s.tls {
			if _, err := a.ensureSecret(ctx, kube, tlsSecret(s.name), a.leaf(ca, s.name)); err != nil {
				return err
			}
		}
		if s.auth {
			if _, err := a.ensureSecret(ctx, kube, authSecret(s.name), credentials(s.user)); err != nil {
				return err
			}
		}
	}
	return nil
}

// leaf makes a stand-in's certificate from the CA, with a PEM keystore:
// the key, then the certificate.
func (a *standins) leaf(ca *corev1.Secret, name string) func() (map[string][]byte, error) {
	return func() (map[string][]byte, error) {
		cert, key, err := newLeaf(a.now(), ca.Data[caCrt], ca.Data["ca.key"], hosts(name, a.opts.Namespace))
		if err != nil {
			return nil, err
		}
		return map[string][]byte{
			"tls.crt": cert, "tls.key": key, caCrt: ca.Data[caCrt],
			"keystore.pem": append(append([]byte{}, key...), cert...),
		}, nil
	}
}

// credentials makes a random password, and for Kafka the SCRAM user.
func credentials(user bool) func() (map[string][]byte, error) {
	return func() (map[string][]byte, error) {
		pw, err := password()
		data := map[string][]byte{"password": []byte(pw)}
		if user {
			data["username"] = []byte(kafkaUser)
		}
		return data, err
	}
}

// generated are the Secrets the add-on made, for Uninstall.
func (a *standins) generated() []runtime.Object {
	var names []string
	if a.tls() {
		names = append(names, caSecret, caCertSecret)
	}
	for _, s := range a.services() {
		names = append(names, tlsSecret(s.name), authSecret(s.name))
	}
	out := make([]runtime.Object, 0, len(names))
	for _, n := range names {
		out = append(out, &corev1.Secret{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{Name: n, Namespace: a.opts.Namespace},
		})
	}
	return out
}

// objects are the stand-ins' Services, Deployments and ConfigMaps.
func (a *standins) objects() ([]*unstructured.Unstructured, error) {
	objs := make([]runtime.Object, 0, 3*(len(a.opts.Redis)+len(a.opts.Kafka)))
	for _, r := range a.opts.Redis {
		objs = append(objs, a.redis(r)...)
	}
	for _, k := range a.opts.Kafka {
		objs = append(objs, a.kafka(k)...)
	}
	return apply.Objects(objs...)
}

// Status reports the stand-ins. It is read-only.
func (a *standins) Status(ctx context.Context, s cluster.Session) (*addon.Status, error) {
	if err := a.opts.check(); err != nil {
		return nil, err
	}
	c, err := a.client(ctx, s)
	if err != nil {
		return nil, err
	}
	return a.status(ctx, c.Kube)
}

func (a *standins) status(ctx context.Context, kube kubernetes.Interface) (*addon.Status, error) {
	st := &addon.Status{Installed: true, Ready: true}
	var versions []string
	check := func(name string, port int) error {
		d, err := kube.AppsV1().Deployments(a.opts.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && !apply.Carries(d.Labels, a.labels())) {
			st.Installed, st.Ready = false, false
			return nil
		}
		if err != nil {
			return fmt.Errorf("standins: %w", err)
		}
		st.Ready = st.Ready && apply.Ready(d)
		st.Endpoints = append(
			st.Endpoints,
			addon.Endpoint{Name: name, Namespace: a.opts.Namespace, Service: name, Port: port},
		)
		return nil
	}
	for _, r := range a.opts.Redis {
		if err := check(r.Name, redisPort); err != nil {
			return nil, err
		}
	}
	if len(a.opts.Redis) > 0 {
		versions = append(versions, "redis "+redisVersion)
	}
	for _, k := range a.opts.Kafka {
		if err := check(k.Name, kafkaPort); err != nil {
			return nil, err
		}
	}
	if len(a.opts.Kafka) > 0 {
		versions = append(versions, "kafka "+kafkaVersion)
	}
	if !st.Installed {
		return &addon.Status{}, nil
	}
	st.Version = strings.Join(versions, ", ")
	return st, nil
}

// Uninstall removes the stand-ins, the Secrets the add-on made, and the
// namespace when the add-on made it; each only while it carries this
// owner's labels.
func (a *standins) Uninstall(ctx context.Context, s cluster.Session) error {
	if err := a.opts.check(); err != nil {
		return err
	}
	c, err := a.client(ctx, s)
	if err != nil {
		return err
	}
	nsObj, err := a.namespace(ctx, c.Kube)
	if err != nil {
		return err
	}
	objs, err := a.objects()
	if err != nil {
		return err
	}
	secrets, err := apply.Objects(a.generated()...)
	if err != nil {
		return err
	}
	all := append(append(nsObj, secrets...), objs...)
	if err = c.Remove(ctx, all, a.labels()); err != nil {
		return fmt.Errorf("standins: %w", err)
	}
	return nil
}

// Endpoint is how to reach one stand-in.
type Endpoint struct {
	// Name is the stand-in's name; Kind is "redis" or "kafka".
	Name, Kind string
	// Address is host:port inside the cluster.
	Address string
	// CASecret names the Secret holding the CA, under "ca.crt", when TLS
	// is on.
	CASecret string
	// AuthSecret names the Secret holding credentials, when they are
	// required: "password", and for Kafka also "username".
	AuthSecret string
	TLS        bool
}

// Endpoints reads the installed stand-ins' endpoints: those whose Service
// exists and carries o.Owner's labels. It is read-only.
func Endpoints(ctx context.Context, s cluster.Session, o Options) ([]Endpoint, error) {
	o = o.withDefaults()
	if err := o.check(); err != nil {
		return nil, err
	}
	c, err := apply.For(ctx, s)
	if err != nil {
		return nil, err
	}
	return endpoints(ctx, c.Kube, o)
}

func endpoints(ctx context.Context, kube kubernetes.Interface, o Options) ([]Endpoint, error) {
	labels := apply.Labels(o.Owner, addonName)
	var out []Endpoint
	add := func(name, kind string, port int, tls, auth bool) error {
		svc, err := kube.CoreV1().Services(o.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && !apply.Carries(svc.Labels, labels)) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("standins: %w", err)
		}
		e := Endpoint{Name: name, Kind: kind, Address: hosts(name, o.Namespace)[0] + ":" + strconv.Itoa(port), TLS: tls}
		if tls {
			e.CASecret = caCertSecret
		}
		if auth {
			e.AuthSecret = authSecret(name)
		}
		out = append(out, e)
		return nil
	}
	for _, r := range o.Redis {
		if err := add(r.Name, "redis", redisPort, r.TLS, r.Auth); err != nil {
			return nil, err
		}
	}
	for _, k := range o.Kafka {
		if err := add(k.Name, "kafka", kafkaPort, k.TLS, k.SCRAM); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// settle waits, within the install's timeout, while the add-on's
// namespace is still being deleted by an earlier Uninstall.
func settle(ctx context.Context, c *apply.Client, o Options) error {
	ctx, cancel := context.WithTimeout(ctx, o.Timeout)
	defer cancel()
	if err := apply.Settled(ctx, c.Kube, o.Namespace, 2*time.Second); err != nil {
		return fmt.Errorf("standins: waiting for namespace %s to be deleted: %w", o.Namespace, err)
	}
	return nil
}
