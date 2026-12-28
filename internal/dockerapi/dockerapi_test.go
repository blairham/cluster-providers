// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package dockerapi_test

import (
	"strings"
	"testing"

	"github.com/blairham/stack-spec/engine"

	"github.com/blairham/cluster-providers/internal/dockerapi"
	"github.com/blairham/cluster-providers/internal/dockertest"
)

func TestReadsADaemon(t *testing.T) {
	for name, d := range map[string]*dockertest.Daemon{"unix": dockertest.Unix(t), "tls": dockertest.TLS(t)} {
		t.Run(name, func(t *testing.T) {
			c, err := dockerapi.New(d.Endpoint)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err = c.Ping(t.Context()); err != nil {
				t.Errorf("Ping: %v", err)
			}
			v, err := c.Version(t.Context())
			if err != nil || v.Version != d.Version {
				t.Errorf("Version = %+v, %v", v, err)
			}
			i, err := c.Info(t.Context())
			if err != nil || i.ID != d.ID {
				t.Errorf("Info = %+v, %v", i, err)
			}
		})
	}
}

func TestTLSIsVerified(t *testing.T) {
	d := dockertest.TLS(t)
	other := dockertest.TLS(t)
	cases := map[string]engine.DockerEndpoint{
		// Another CA: the daemon's certificate does not verify.
		"wrong CA": {Host: d.Endpoint.Host, TLS: &engine.DockerTLS{
			CA: other.Endpoint.TLS.CA, Cert: d.Endpoint.TLS.Cert, Key: d.Endpoint.TLS.Key,
		}},
		// No client certificate: the daemon refuses the handshake.
		"no client certificate": {Host: d.Endpoint.Host, TLS: &engine.DockerTLS{CA: d.Endpoint.TLS.CA}},
		// Plain HTTP to a TLS port.
		"no TLS": {Host: d.Endpoint.Host},
	}
	for name, ep := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := dockerapi.New(ep)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := c.Ping(t.Context()); err == nil {
				t.Error("Ping succeeded")
			}
		})
	}
	// The positive control: the same daemon with its own material answers.
	c, err := dockerapi.New(d.Endpoint)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Ping(t.Context()); err != nil {
		t.Errorf("Ping with the right material: %v", err)
	}
}

func TestRefusesWhatItDoesNotSpeak(t *testing.T) {
	for _, host := range []string{"ssh://user@host", "npipe:////./pipe/docker_engine", "http://host"} {
		if _, err := dockerapi.New(engine.DockerEndpoint{Host: host}); !dockerapi.IsUnsupportedScheme(err) {
			t.Errorf("New(%q) = %v, want an unsupported scheme", host, err)
		}
	}
	for _, host := range []string{"unix://", "tcp://"} {
		if _, err := dockerapi.New(engine.DockerEndpoint{Host: host}); err == nil || dockerapi.IsUnsupportedScheme(err) {
			t.Errorf("New(%q) = %v, want an error naming what is missing", host, err)
		}
	}
	_, err := dockerapi.New(engine.DockerEndpoint{Host: "tcp://h:2376", TLS: &engine.DockerTLS{Cert: []byte("x")}})
	if err == nil || !strings.Contains(err.Error(), "both") {
		t.Errorf("a cert without its key = %v", err)
	}
}
