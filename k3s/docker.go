// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package k3s

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

const (
	defaultDockerHost = client.DefaultDockerHost
	loopback          = "127.0.0.1"
	anyAddress        = "0.0.0.0"
	apiPort           = "6443/tcp"
	kubeconfigPath    = "/etc/rancher/k3s/k3s.yaml"
	removeTimeout     = 2 * time.Minute
	// The fixed subnets are /24s of 10.214.0.0/16, starting at one the
	// cluster's name picks, so clusters made at once rarely try the same one
	// first.
	subnetTries = 256
)

// Labels on everything a cluster is made of.
const (
	// LabelCluster holds the cluster's name.
	LabelCluster = "io.github.blairham.cluster-providers.k3s.cluster"
	// LabelOwner holds the owner that created it, for a person reading
	// docker's listings; ownership itself is the record under the state
	// directory, which adoption can change.
	LabelOwner = "io.github.blairham.cluster-providers.k3s.owner"
)

// errNoContainer is Find's answer for a cluster with no container.
var errNoContainer = errors.New("no container")

// containerName is what a cluster's container and network are called.
func containerName(cluster string) string { return "k3s-" + cluster }

// node is a cluster's container as the provider sees it.
type node struct {
	ID      string
	Running bool
	// APIPort is the host port the API server is published on; 0 while the
	// container is not running.
	APIPort int
}

// createSpec is the cluster to create.
type createSpec struct {
	Name  string
	Image string
	Owner string
	Bind  string
	Args  []string
}

// backend is the part of docker the provider uses, so tests can stand in
// for it.
type backend interface {
	// Find returns the cluster's container, or errNoContainer when it has
	// none.
	Find(ctx context.Context, name string) (*node, error)
	// Create makes the cluster's network and container and starts it.
	Create(ctx context.Context, s createSpec) (*node, error)
	// Kubeconfig reads k3s's own kubeconfig out of the container.
	Kubeconfig(ctx context.Context, id string) ([]byte, error)
	// Remove deletes every container (with its volumes) and network
	// carrying the cluster's label. Nothing found is not an error.
	Remove(ctx context.Context, name string) error
}

// dockerEngine is backend through the docker Engine API.
type dockerEngine struct {
	host   string
	tlsDir string
}

func newEngine(ep endpoint, tlsDir string) (backend, error) {
	e := &dockerEngine{host: ep.host, tlsDir: tlsDir}
	// Fail on a malformed endpoint now rather than on first use.
	cli, err := e.client()
	if err != nil {
		return nil, err
	}
	_ = cli.Close() //nolint:errcheck // a new client holds no connection
	return e, nil
}

// client connects to the named endpoint only: nothing is read from the
// environment or the docker CLI's configuration.
func (e *dockerEngine) client() (*client.Client, error) {
	opts := []client.Opt{client.WithHost(e.host)}
	if e.tlsDir != "" {
		opts = append(opts, client.WithTLSClientConfig(
			filepath.Join(e.tlsDir, "ca.pem"),
			filepath.Join(e.tlsDir, "cert.pem"),
			filepath.Join(e.tlsDir, "key.pem"),
		))
	}
	cli, err := client.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("docker %s: %w", e.host, err)
	}
	return cli, nil
}

func clusterFilter(name string) client.Filters {
	return client.Filters{}.Add("label", LabelCluster+"="+name)
}

func (e *dockerEngine) Find(ctx context.Context, name string) (*node, error) {
	cli, err := e.client()
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // nothing to report on close
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: clusterFilter(name)})
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}
	if len(list.Items) == 0 {
		return nil, errNoContainer
	}
	return inspect(ctx, cli, list.Items[0].ID)
}

// inspect reads a container's state and the host port its API server got.
func inspect(ctx context.Context, cli *client.Client, id string) (*node, error) {
	ins, err := cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		return nil, fmt.Errorf("inspecting container %s: %w", id, err)
	}
	n := &node{ID: id}
	if st := ins.Container.State; st != nil {
		n.Running = st.Running
	}
	if ns := ins.Container.NetworkSettings; ns != nil && n.Running {
		port, err := publishedPort(ns.Ports)
		if err != nil {
			return nil, err
		}
		n.APIPort = port
	}
	return n, nil
}

// publishedPort is the host port docker gave the API server.
func publishedPort(ports network.PortMap) (int, error) {
	for _, b := range ports[network.MustParsePort(apiPort)] {
		if p, err := strconv.Atoi(b.HostPort); err == nil && p > 0 {
			return p, nil
		}
	}
	return 0, errors.New("the API server's port is not published")
}

func (e *dockerEngine) Create(ctx context.Context, s createSpec) (*node, error) {
	cli, err := e.client()
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // nothing to report on close
	if ierr := ensureImage(ctx, cli, s.Image); ierr != nil {
		return nil, ierr
	}
	labels := map[string]string{LabelCluster: s.Name, LabelOwner: s.Owner}
	subnet, err := createNetwork(ctx, cli, s.Name, labels)
	if err != nil {
		return nil, err
	}
	created, err := cli.ContainerCreate(ctx, createOptions(s, subnet.Addr().Next().Next(), labels))
	if err != nil {
		return nil, fmt.Errorf("creating the k3s container: %w", err)
	}
	if _, err := cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return nil, fmt.Errorf("starting k3s: %w", err)
	}
	return inspect(ctx, cli, created.ID)
}

// createOptions is a cluster's container at ip, its address on the
// cluster's own network (.1 is the gateway).
func createOptions(s createSpec, ip netip.Addr, labels map[string]string) client.ContainerCreateOptions {
	p := network.MustParsePort(apiPort)
	name := containerName(s.Name)
	return client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image:        s.Image,
			Hostname:     name,
			Cmd:          s.Args,
			Env:          []string{"K3S_KUBECONFIG_MODE=600"},
			Labels:       labels,
			ExposedPorts: network.PortSet{p: struct{}{}},
		},
		HostConfig: &container.HostConfig{
			Privileged: true,
			Tmpfs:      map[string]string{"/run": "", "/var/run": ""},
			// An empty host port is one docker picks as the container starts,
			// so two clusters made at once never race for a port.
			PortBindings:  network.PortMap{p: []network.PortBinding{{HostIP: netip.MustParseAddr(s.Bind)}}},
			RestartPolicy: container.RestartPolicy{Name: container.RestartPolicyUnlessStopped},
		},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			name: {IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: ip}},
		}},
	}
}

// ensureImage pulls image unless the daemon has it.
func ensureImage(ctx context.Context, cli *client.Client, image string) error {
	if _, err := cli.ImageInspect(ctx, image); err == nil {
		return nil
	} else if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspecting image %s: %w", image, err)
	}
	resp, err := cli.ImagePull(ctx, image, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pulling %s: %w", image, err)
	}
	if err := resp.Wait(ctx); err != nil {
		return fmt.Errorf("pulling %s: %w", image, err)
	}
	return nil
}

// createNetwork creates the cluster's bridge network on the first free /24
// and returns its subnet.
func createNetwork(
	ctx context.Context,
	cli *client.Client,
	name string,
	labels map[string]string,
) (netip.Prefix, error) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(name))
	start := int(h.Sum32() % subnetTries)
	var last error
	for i := range subnetTries {
		subnet := subnetAt((start + i) % subnetTries)
		_, err := cli.NetworkCreate(ctx, containerName(name), client.NetworkCreateOptions{
			Driver: "bridge",
			Labels: labels,
			IPAM: &network.IPAM{Config: []network.IPAMConfig{{
				Subnet:  subnet,
				Gateway: subnet.Addr().Next(),
			}}},
		})
		if err == nil {
			return subnet, nil
		}
		if !strings.Contains(strings.ToLower(err.Error()), "overlap") {
			return netip.Prefix{}, fmt.Errorf("creating network %s: %w", containerName(name), err)
		}
		last = err
	}
	return netip.Prefix{}, fmt.Errorf("creating network %s: no free /24 in 10.214.0.0/16: %w", containerName(name), last)
}

func subnetAt(i int) netip.Prefix {
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 214, byte(i), 0}), 24)
}

func (e *dockerEngine) Kubeconfig(ctx context.Context, id string) ([]byte, error) {
	cli, err := e.client()
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // nothing to report on close
	res, err := cli.CopyFromContainer(ctx, id, client.CopyFromContainerOptions{SourcePath: kubeconfigPath})
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Content.Close() }() //nolint:errcheck // read in full; the read error is the one to report
	tr := tar.NewReader(res.Content)
	if _, err := tr.Next(); err != nil {
		return nil, fmt.Errorf("reading %s: %w", kubeconfigPath, err)
	}
	return io.ReadAll(tr)
}

func (e *dockerEngine) Remove(ctx context.Context, name string) error {
	cli, err := e.client()
	if err != nil {
		return err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // nothing to report on close
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	f := clusterFilter(name)
	list, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
	if err != nil {
		return fmt.Errorf("listing containers: %w", err)
	}
	var errs []error
	for _, c := range list.Items {
		_, rerr := cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		if rerr != nil && !cerrdefs.IsNotFound(rerr) {
			errs = append(errs, fmt.Errorf("removing container %s: %w", c.ID, rerr))
		}
	}
	nets, err := cli.NetworkList(ctx, client.NetworkListOptions{Filters: f})
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("listing networks: %w", err))...)
	}
	for _, n := range nets.Items {
		if _, rerr := cli.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{}); rerr != nil && !cerrdefs.IsNotFound(rerr) {
			errs = append(errs, fmt.Errorf("removing network %s: %w", n.Name, rerr))
		}
	}
	return errors.Join(errs...)
}
