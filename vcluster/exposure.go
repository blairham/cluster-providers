// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/slot"
)

// apiPort is the control plane's API port in its pod.
const apiPort = 8443

// Exposure is how the caller reaches a virtual cluster's API server. It is
// used in steps, because the API server's certificate must name the
// address before the virtual cluster starts, and whatever the address
// needed is given back only when the virtual cluster is deleted, perhaps by
// another process.
type Exposure interface {
	// Name identifies the exposure, such as "port-forward".
	Name() string
	// Prepare runs before the virtual cluster is installed. It claims
	// whatever the address needs and says how the API server's Service is
	// shaped and which names its certificate carries.
	Prepare(ctx context.Context, host cluster.Session, vc Instance) (*Plan, error)
	// Connect returns the address a session dials, once the virtual
	// cluster runs. The session owns the connection and closes it.
	Connect(ctx context.Context, host cluster.Session, vc Instance) (*Connection, error)
	// Release gives back what Prepare claimed, when the virtual cluster is
	// deleted. Releasing what is not held is not an error.
	Release(ctx context.Context, host cluster.Session, vc Instance) error
}

// Instance names one virtual cluster on its host.
type Instance struct {
	// Name is the virtual cluster's name; Namespace is its host namespace.
	Name, Namespace string
	// Service is the host Service in front of the API server.
	Service string
}

// Plan is what an exposure needs from the install.
type Plan struct {
	// ServiceType is the API server Service's type: "ClusterIP",
	// "NodePort" or "LoadBalancer".
	ServiceType string
	// SANs are extra names and addresses the certificate must carry.
	SANs []string
	// NodePort is the node port to use for a "NodePort" Service; zero lets
	// the host choose.
	NodePort int
}

// Connection is a reachable API server.
type Connection struct {
	// Close ends the connection, such as a port-forward. Nil means
	// nothing to close.
	Close func() error
	// Server is the URL to dial, such as "https://127.0.0.1:52011".
	Server string
	// ServerName is the name TLS verifies the certificate against.
	ServerName string
}

func hostKube(ctx context.Context, host cluster.Session) (kubernetes.Interface, error) {
	cfg, err := cluster.RESTConfig(ctx, host)
	if err != nil {
		return nil, err
	}
	return kubernetes.NewForConfig(cfg)
}

// PortForward returns the default exposure: a port-forward from the
// caller's loopback to the API server pod, owned by the session.
func PortForward() Exposure { return portForward{} }

type portForward struct{}

func (portForward) Name() string { return "port-forward" }

func (portForward) Prepare(context.Context, cluster.Session, Instance) (*Plan, error) {
	return &Plan{ServiceType: "ClusterIP"}, nil
}

func (portForward) Release(context.Context, cluster.Session, Instance) error { return nil }

func (portForward) Connect(ctx context.Context, host cluster.Session, vc Instance) (*Connection, error) {
	cfg, err := cluster.RESTConfig(ctx, host)
	if err != nil {
		return nil, err
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	pod := vc.Name + "-0"
	p, err := kube.CoreV1().Pods(vc.Namespace).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("the control plane pod: %w", err)
	}
	if p.Status.Phase != corev1.PodRunning {
		return nil, fmt.Errorf("the control plane pod %s is %s", pod, p.Status.Phase)
	}
	transport, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return nil, err
	}
	u := kube.CoreV1().
		RESTClient().
		Post().
		Resource("pods").
		Namespace(vc.Namespace).
		Name(pod).
		SubResource("portforward").
		URL()
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, u)
	stop, ready := make(chan struct{}), make(chan struct{})
	fw, err := portforward.NewOnAddresses(
		dialer,
		[]string{"127.0.0.1"},
		[]string{"0:" + strconv.Itoa(apiPort)},
		stop,
		ready,
		io.Discard,
		io.Discard,
	)
	if err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- fw.ForwardPorts() }()
	select {
	case <-ready:
	case err = <-done:
		return nil, fmt.Errorf("port-forward: %w", err)
	case <-ctx.Done():
		close(stop)
		return nil, ctx.Err()
	}
	ports, err := fw.GetPorts()
	if err != nil || len(ports) == 0 {
		close(stop)
		return nil, fmt.Errorf("port-forward: no local port: %w", err)
	}
	closed := false
	return &Connection{
		Server:     "https://127.0.0.1:" + strconv.Itoa(int(ports[0].Local)),
		ServerName: "localhost",
		Close: func() error {
			if !closed {
				closed = true
				close(stop)
			}
			return nil
		},
	}, nil
}

// LoadBalancer returns an exposure through a Service of type LoadBalancer
// on the host. It needs a host whose capabilities provide load balancers,
// and refuses one that does not. The control plane adds the address the
// host assigns to its certificate.
func LoadBalancer() Exposure { return loadBalancer{} }

type loadBalancer struct{}

func (loadBalancer) Name() string { return "load-balancer" }

func (loadBalancer) Prepare(_ context.Context, host cluster.Session, _ Instance) (*Plan, error) {
	if host.Capabilities().LoadBalancer != cluster.LoadBalancerProvided {
		return nil, &cluster.UnsupportedError{Provider: host.Cluster().Provider, Op: "serving a LoadBalancer Service"}
	}
	return &Plan{ServiceType: "LoadBalancer"}, nil
}

func (loadBalancer) Release(context.Context, cluster.Session, Instance) error { return nil }

func (loadBalancer) Connect(ctx context.Context, host cluster.Session, vc Instance) (*Connection, error) {
	kube, err := hostKube(ctx, host)
	if err != nil {
		return nil, err
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		svc, gerr := kube.CoreV1().Services(vc.Namespace).Get(ctx, vc.Service, metav1.GetOptions{})
		if gerr != nil {
			return nil, fmt.Errorf("the API server Service: %w", gerr)
		}
		for _, in := range svc.Status.LoadBalancer.Ingress {
			addr := in.IP
			if in.Hostname != "" {
				addr = in.Hostname
			}
			if addr != "" {
				return &Connection{Server: "https://" + addr + ":443", ServerName: addr}, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for a load balancer address: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

// Slot returns an exposure through one slot of a pool of addresses made
// ahead of time: it claims a slot with p and reaches the API server at
// address(slot), a URL the pool's owner has already routed to the host
// node port nodePort(slot). The claimant is the virtual cluster: the
// pool's Holder is set to its host namespace, prefixed with p.Holder when
// that is set. Every Connect renews the claim, so p.Duration should outlast
// the longest gap between sessions; Delete releases it.
func Slot(p slot.Pool, address func(slot int) string, nodePort func(slot int) int) Exposure {
	return slotExposure{pool: p, address: address, nodePort: nodePort}
}

type slotExposure struct {
	address  func(int) string
	nodePort func(int) int
	pool     slot.Pool
}

func (slotExposure) Name() string { return "slot" }

func (s slotExposure) claim(ctx context.Context, host cluster.Session, vc Instance) (*slot.Claim, error) {
	if s.address == nil || s.nodePort == nil {
		return nil, errors.New("the slot exposure needs an address and a node port for each slot")
	}
	kube, err := hostKube(ctx, host)
	if err != nil {
		return nil, err
	}
	p := s.pool
	if p.Holder == "" {
		p.Holder = vc.Namespace
	} else {
		p.Holder += "/" + vc.Namespace
	}
	return p.Claim(ctx, kube)
}

func (s slotExposure) Prepare(ctx context.Context, host cluster.Session, vc Instance) (*Plan, error) {
	c, err := s.claim(ctx, host, vc)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(s.address(c.Slot))
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("slot %d's address %q is not a URL with a host", c.Slot, s.address(c.Slot))
	}
	return &Plan{ServiceType: "NodePort", NodePort: s.nodePort(c.Slot), SANs: []string{u.Hostname()}}, nil
}

func (s slotExposure) Connect(ctx context.Context, host cluster.Session, vc Instance) (*Connection, error) {
	c, err := s.claim(ctx, host, vc)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(s.address(c.Slot))
	if err != nil {
		return nil, fmt.Errorf("slot %d's address: %w", c.Slot, err)
	}
	return &Connection{Server: u.String(), ServerName: u.Hostname()}, nil
}

func (s slotExposure) Release(ctx context.Context, host cluster.Session, vc Instance) error {
	c, err := s.claim(ctx, host, vc)
	if errors.Is(err, slot.ErrFull) {
		return nil // held by others only: nothing of ours to give back
	}
	if err != nil {
		return err
	}
	return c.Release(ctx)
}

// NodePort returns an exposure through a fixed node port on the host that
// the caller already fronts at address, host:port, such as a proxy of its
// own on its loopback ("127.0.0.1:41234"). The API server's Service is a
// NodePort on nodePort, its certificate names address's host, and sessions
// dial https://address. It claims nothing, so Release frees nothing.
func NodePort(nodePort int, address string) Exposure {
	return nodePortExposure{nodePort: nodePort, address: address, kube: hostKube}
}

type nodePortExposure struct {
	kube     func(context.Context, cluster.Session) (kubernetes.Interface, error)
	address  string
	nodePort int
}

func (nodePortExposure) Name() string { return "node-port" }

// host is the host part of the address, which the certificate must name.
func (e nodePortExposure) host() (string, error) {
	h, _, err := net.SplitHostPort(e.address)
	if err != nil || h == "" {
		return "", fmt.Errorf("the address %q is not host:port", e.address)
	}
	return h, nil
}

func (e nodePortExposure) Prepare(context.Context, cluster.Session, Instance) (*Plan, error) {
	h, err := e.host()
	if err != nil {
		return nil, err
	}
	return &Plan{ServiceType: "NodePort", NodePort: e.nodePort, SANs: []string{h}}, nil
}

// Connect checks that the API server's Service serves the node port the
// address fronts, so a virtual cluster installed some other way fails here,
// naming both ports, rather than at the first request through the address.
func (e nodePortExposure) Connect(ctx context.Context, host cluster.Session, vc Instance) (*Connection, error) {
	h, err := e.host()
	if err != nil {
		return nil, err
	}
	kube, err := e.kube(ctx, host)
	if err != nil {
		return nil, err
	}
	svc, err := kube.CoreV1().Services(vc.Namespace).Get(ctx, vc.Service, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("the API server Service: %w", err)
	}
	if got := int(httpsNodePort(svc)); got != e.nodePort {
		return nil, fmt.Errorf("the API server Service %s serves node port %d, not %d", vc.Service, got, e.nodePort)
	}
	return &Connection{Server: "https://" + e.address, ServerName: h}, nil
}

func (nodePortExposure) Release(context.Context, cluster.Session, Instance) error { return nil }

// httpsNodePort is the node port of the Service's "https" port, or zero.
func httpsNodePort(svc *corev1.Service) int32 {
	for _, p := range svc.Spec.Ports {
		if p.Name == "https" {
			return p.NodePort
		}
	}
	return 0
}
