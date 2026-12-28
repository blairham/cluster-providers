// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/slot"
)

// The exposure types [ExposureOptions.Type] names.
const (
	ExposurePortForward  = "port-forward"
	ExposureLoadBalancer = "load-balancer"
	ExposureSlot         = "slot"
	ExposureNodePort     = "node-port"
)

// The node port range a slot's or the node-port exposure's node port must
// fall in: the Kubernetes default.
const (
	minNodePort = 30000
	maxNodePort = 32767
)

// DriverOptions are the provider's options as a backend gives them: plain
// data, decoded from YAML, where [Options] holds Go values.
type DriverOptions struct {
	// Values are chart values merged over the package's ([Options.Values]).
	Values map[string]any `yaml:"values"`
	// Exposure chooses how the API server is reached.
	Exposure ExposureOptions `yaml:"exposure"`
	// NamespacePrefix prefixes each virtual cluster's host namespace.
	// Empty means "vcluster-".
	NamespacePrefix string `yaml:"namespacePrefix"`
	// Namespace is the exact host namespace the virtual cluster lives in,
	// in place of NamespacePrefix and its name ([Options.Namespace]).
	// Setting both is an error.
	Namespace string `yaml:"namespace"`
	// Timeout bounds how long Ensure waits for a new virtual cluster to
	// run, such as "10m". Zero means five minutes.
	Timeout time.Duration `yaml:"timeout"`
}

// ExposureOptions choose an [Exposure].
type ExposureOptions struct {
	// Slot configures the "slot" exposure, and only it.
	Slot *SlotOptions `yaml:"slot"`
	// Type is "port-forward" (the default when empty), "load-balancer",
	// "slot" or "node-port".
	Type string `yaml:"type"`
	// Address is where the caller reaches NodePort, as host:port, such as
	// "127.0.0.1:41234": the "node-port" exposure's, and only its. The
	// caller fronts the node port itself, such as with its own proxy.
	Address string `yaml:"address"`
	// NodePort is the host node port of the API server's Service: the
	// "node-port" exposure's, and only its.
	NodePort int `yaml:"nodePort"`
}

// SlotOptions configure the "slot" exposure: a pool of addresses a load
// balancer already routes, one per slot, to node ports on the host.
//
// Slot i is reached at Address with "{slot}" replaced by i and "{port}" by
// Port+i, and the load balancer routes it to node port NodePort+i.
type SlotOptions struct {
	// Namespace and Name name the pool: its Leases are "<Name>-<slot>" in
	// Namespace, which must exist on the host.
	Namespace string `yaml:"namespace"`
	Name      string `yaml:"name"`
	// Holder prefixes each claim's holder, the virtual cluster's host
	// namespace. Empty means the namespace alone.
	Holder string `yaml:"holder"`
	// Address is the URL template of a slot's address, such as
	// "https://lb.example.dev:{port}".
	Address string `yaml:"address"`
	// Size is the number of slots.
	Size int `yaml:"size"`
	// Duration is how long a claim lasts without renewal, such as "24h".
	// Zero means 24 hours.
	Duration time.Duration `yaml:"duration"`
	// Port is slot 0's port; slot i's is Port+i. Used only through
	// "{port}" in Address.
	Port int `yaml:"port"`
	// NodePort is slot 0's node port on the host; slot i's is NodePort+i.
	NodePort int `yaml:"nodePort"`
}

// Driver returns the provider's driver, a [cluster.LayeredDriver]: it opens
// only on a host ([cluster.Registry.OpenOn]), from [DriverOptions].
func Driver() cluster.LayeredDriver { return driver{} }

type driver struct{}

func (driver) Name() string { return Name() }
func (driver) Options() any { return &DriverOptions{} }

func (driver) Open(context.Context, any, cluster.Settings) (cluster.Provider, error) {
	return nil, &cluster.OptionsError{Provider: Name(), Problems: []string{"no host provider: open it on a host"}}
}

func (driver) OpenOn(
	_ context.Context, host cluster.Provider, hostRef cluster.Ref, options any, s cluster.Settings,
) (cluster.Provider, error) {
	d, ok := options.(*DriverOptions)
	if !ok || d == nil {
		return nil, &cluster.OptionsError{Provider: Name(), Problems: []string{
			fmt.Sprintf("options are %T, want *DriverOptions", options),
		}}
	}
	o, err := d.Options()
	if err != nil {
		return nil, err
	}
	return New(host, hostRef, o, s)
}

// Options returns the [Options] d describes, or a [*cluster.OptionsError]
// listing every problem.
func (d DriverOptions) Options() (Options, error) {
	exp, problems := d.Exposure.exposure()
	if d.Timeout < 0 {
		problems = append(problems, "timeout is negative")
	}
	if d.Namespace != "" && d.NamespacePrefix != "" {
		problems = append(problems, "namespace and namespacePrefix are both set: choose one")
	}
	if len(problems) > 0 {
		return Options{}, &cluster.OptionsError{Provider: Name(), Problems: problems}
	}
	return Options{
		Exposure:        exp,
		NamespacePrefix: d.NamespacePrefix,
		Namespace:       d.Namespace,
		Timeout:         d.Timeout,
		Values:          d.Values,
	}, nil
}

func (e ExposureOptions) exposure() (Exposure, []string) {
	if e.Slot != nil && e.Type != ExposureSlot {
		return nil, []string{fmt.Sprintf("exposure.slot is set but exposure.type is %q, not %q", e.Type, ExposureSlot)}
	}
	if (e.NodePort != 0 || e.Address != "") && e.Type != ExposureNodePort {
		return nil, []string{fmt.Sprintf("exposure.nodePort or exposure.address is set but exposure.type is %q, not %q",
			e.Type, ExposureNodePort)}
	}
	switch e.Type {
	case "", ExposurePortForward:
		return PortForward(), nil
	case ExposureLoadBalancer:
		return LoadBalancer(), nil
	case ExposureSlot:
		if e.Slot == nil {
			return nil, []string{"exposure.type is slot but exposure.slot is not set"}
		}
		return e.Slot.exposure()
	case ExposureNodePort:
		if problems := checkNodePort(e.NodePort, e.Address); len(problems) > 0 {
			return nil, problems
		}
		return NodePort(e.NodePort, e.Address), nil
	default:
		return nil, []string{fmt.Sprintf("unknown exposure.type %q (want %s, %s, %s or %s)",
			e.Type, ExposurePortForward, ExposureLoadBalancer, ExposureSlot, ExposureNodePort)}
	}
}

// checkNodePort lists every problem with the node-port exposure's options.
func checkNodePort(nodePort int, address string) []string {
	var problems []string
	switch {
	case nodePort == 0:
		problems = append(problems, "exposure.type is node-port but exposure.nodePort is not set")
	case nodePort < minNodePort || nodePort > maxNodePort:
		problems = append(
			problems,
			fmt.Sprintf("exposure.nodePort %d is outside %d to %d", nodePort, minNodePort, maxNodePort),
		)
	}
	if address == "" {
		problems = append(problems, "exposure.type is node-port but exposure.address is not set")
	} else if host, port, err := net.SplitHostPort(address); err != nil || host == "" || !validPort(port) {
		problems = append(problems, fmt.Sprintf("exposure.address %q is not host:port", address))
	}
	return problems
}

func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

func (s SlotOptions) exposure() (Exposure, []string) {
	if problems := s.check(); len(problems) > 0 {
		return nil, problems
	}
	d := s.Duration
	if d == 0 {
		d = 24 * time.Hour
	}
	p := slot.Pool{Namespace: s.Namespace, Name: s.Name, Holder: s.Holder, Size: s.Size, Duration: d}
	return Slot(p, s.address, func(i int) int { return s.NodePort + i }), nil
}

// check lists every problem with s.
func (s SlotOptions) check() []string {
	var problems []string
	if s.Namespace == "" || s.Name == "" {
		problems = append(problems, "exposure.slot needs a namespace and a name")
	}
	if s.Size < 1 {
		problems = append(problems, "exposure.slot.size must be at least 1")
	}
	if s.Duration < 0 {
		problems = append(problems, "exposure.slot.duration is negative")
	}
	if s.NodePort < minNodePort || s.NodePort+max(s.Size, 1)-1 > maxNodePort {
		problems = append(problems, fmt.Sprintf("exposure.slot.nodePort %d to %d is outside %d to %d",
			s.NodePort, s.NodePort+max(s.Size, 1)-1, minNodePort, maxNodePort))
	}
	if strings.Contains(s.Address, "{port}") && (s.Port < 1 || s.Port+max(s.Size, 1)-1 > 65535) {
		problems = append(problems, "exposure.slot.port must give every slot a port from 1 to 65535")
	}
	if u, err := url.Parse(s.address(0)); s.Address == "" || err != nil || u.Scheme != "https" || u.Hostname() == "" {
		problems = append(problems, fmt.Sprintf("exposure.slot.address %q is not an https URL with a host", s.Address))
	}
	return problems
}

// address is slot i's address.
func (s SlotOptions) address(i int) string {
	return strings.NewReplacer("{slot}", strconv.Itoa(i), "{port}", strconv.Itoa(s.Port+i)).Replace(s.Address)
}
