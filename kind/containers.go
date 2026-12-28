// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kind

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"sigs.k8s.io/kind/pkg/exec"
)

// runtimeCLI drives the registry container through the container runtime's
// command, as the kind library drives its nodes: through the library's
// command runner, which inherits the program's environment (the package
// documentation's first departure), so it reaches the same runtime the
// nodes are on.
type runtimeCLI struct {
	bin string
}

func cliContainers(runtime string) containers {
	if runtime == "" {
		runtime = RuntimeDocker
	}
	return runtimeCLI{bin: runtime}
}

// run runs the runtime's command and returns its standard output; a failure
// carries what the command printed, for a person to read.
func (r runtimeCLI) run(stdin []byte, args ...string) ([]byte, error) {
	var out, stderr bytes.Buffer
	cmd := exec.Command(r.bin, args...).SetStdout(&out).SetStderr(&stderr)
	if stdin != nil {
		cmd.SetStdin(bytes.NewReader(stdin))
	}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		var re *exec.RunError
		if errors.As(err, &re) && msg != "" {
			return nil, fmt.Errorf("%s %s: %s", r.bin, strings.Join(args, " "), msg)
		}
		return nil, fmt.Errorf("%s %s: %w", r.bin, strings.Join(args, " "), err)
	}
	return out.Bytes(), nil
}

// inspected is the part of the runtime's container inspection the provider
// reads; docker and podman agree on it.
type inspected struct {
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	HostConfig struct {
		PortBindings map[string][]struct {
			HostPort string `json:"HostPort"`
		} `json:"PortBindings"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]json.RawMessage `json:"Networks"`
	} `json:"NetworkSettings"`
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
}

func (r runtimeCLI) Inspect(name string) (*container, error) {
	// Listing first tells a missing container from a failed inspection
	// without reading the runtime's error text.
	out, err := r.run(nil, "ps", "-a", "--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	if !slices.Contains(strings.Fields(string(out)), name) {
		return nil, errNoContainer
	}
	out, err = r.run(nil, "inspect", "--type", "container", "--format", "{{json .}}", name)
	if err != nil {
		return nil, err
	}
	var in inspected
	if err := json.Unmarshal(bytes.TrimSpace(out), &in); err != nil {
		return nil, fmt.Errorf("reading the inspection of %s: %w", name, err)
	}
	c := &container{Labels: in.Config.Labels, Running: in.State.Running}
	for n := range in.NetworkSettings.Networks {
		c.Networks = append(c.Networks, n)
	}
	slices.Sort(c.Networks)
	if b := in.HostConfig.PortBindings[strconv.Itoa(registryPort)+"/tcp"]; len(b) > 0 {
		// A port that does not parse is no port: Ensure refuses the registry.
		if port, perr := strconv.Atoi(b[0].HostPort); perr == nil {
			c.HostPort = port
		}
	}
	return c, nil
}

func (r runtimeCLI) RunRegistry(name, network string, labels map[string]string, hostPort int) error {
	keys := slices.Sorted(maps.Keys(labels))
	args := make([]string, 0, 10+2*len(keys))
	args = append(args, "run", "--detach", "--restart=always", "--name", name, "--network", network)
	for _, k := range keys {
		args = append(args, "--label", k+"="+labels[k])
	}
	args = append(args, "--publish", fmt.Sprintf("127.0.0.1:%d:%d", hostPort, registryPort), registryImage)
	_, err := r.run(nil, args...)
	return err
}

func (r runtimeCLI) Start(name string) error {
	_, err := r.run(nil, "start", name)
	return err
}

func (r runtimeCLI) Connect(network, name string) error {
	_, err := r.run(nil, "network", "connect", network, name)
	return err
}

func (r runtimeCLI) Remove(name string) error {
	_, err := r.run(nil, "rm", "--force", name)
	return err
}

func (r runtimeCLI) WriteFile(node, file string, data []byte) error {
	if _, err := r.run(nil, "exec", node, "mkdir", "-p", path.Dir(file)); err != nil {
		return err
	}
	_, err := r.run(data, "exec", "-i", node, "cp", "/dev/stdin", file)
	return err
}
