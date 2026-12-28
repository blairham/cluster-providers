// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package dockerapi is the little of the Docker Engine API this module
// reads, over the standard library alone: ping, version and info, at an
// endpoint stack-spec's engine.DockerEndpoint names (a unix socket, or tcp
// with or without TLS). TLS is always verified.
package dockerapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/blairham/stack-spec/engine"
)

// Client reads one Docker API.
type Client struct {
	http *http.Client
	// base is the URL requests are made against: http://docker for a unix
	// socket, http(s)://host:port for tcp.
	base string
}

// errScheme is an endpoint whose scheme this package does not speak, such
// as ssh:// or npipe://.
var errScheme = errors.New("dockerapi: unsupported endpoint scheme")

// IsUnsupportedScheme reports whether err is an endpoint with a scheme this
// package does not speak.
func IsUnsupportedScheme(err error) bool { return errors.Is(err, errScheme) }

// New returns a client for ep. A unix endpoint ignores TLS; a tcp endpoint
// with TLS verifies the daemon against TLS.CA (or the system roots) and
// presents TLS.Cert and TLS.Key when both are set.
func New(ep engine.DockerEndpoint) (*Client, error) {
	u, err := url.Parse(ep.Host)
	if err != nil {
		return nil, fmt.Errorf("dockerapi: host %q: %w", ep.Host, err)
	}
	tr := &http.Transport{
		Proxy:                 nil,
		ResponseHeaderTimeout: time.Minute,
		IdleConnTimeout:       30 * time.Second,
	}
	c := &Client{http: &http.Client{Transport: tr}}
	switch u.Scheme {
	case "unix":
		path := u.Path
		if path == "" {
			return nil, fmt.Errorf("dockerapi: host %q names no socket", ep.Host)
		}
		var d net.Dialer
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", path)
		}
		c.base = "http://docker"
	case "tcp":
		if u.Host == "" {
			return nil, fmt.Errorf("dockerapi: host %q names no address", ep.Host)
		}
		if ep.TLS == nil {
			c.base = "http://" + u.Host
			break
		}
		cfg, terr := tlsConfig(ep.TLS)
		if terr != nil {
			return nil, terr
		}
		tr.TLSClientConfig = cfg
		c.base = "https://" + u.Host
	default:
		return nil, fmt.Errorf("%w: %q in %q (unix and tcp are supported)", errScheme, u.Scheme, ep.Host)
	}
	return c, nil
}

func tlsConfig(t *engine.DockerTLS) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if len(t.CA) > 0 {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(t.CA) {
			return nil, errors.New("dockerapi: the TLS CA holds no PEM certificate")
		}
		cfg.RootCAs = pool
	}
	switch {
	case len(t.Cert) > 0 && len(t.Key) > 0:
		pair, err := tls.X509KeyPair(t.Cert, t.Key)
		if err != nil {
			return nil, fmt.Errorf("dockerapi: the TLS client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{pair}
	case len(t.Cert) > 0 || len(t.Key) > 0:
		return nil, errors.New("dockerapi: a TLS client certificate needs both its cert and key")
	default:
	}
	return cfg, nil
}

// Close releases idle connections.
func (c *Client) Close() { c.http.CloseIdleConnections() }

// Ping is GET /_ping: nil when the daemon answers OK.
func (c *Client) Ping(ctx context.Context) error {
	b, err := c.get(ctx, "/_ping")
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(b)) != "OK" {
		return fmt.Errorf("dockerapi: /_ping answered %q, want OK", b)
	}
	return nil
}

// Version is the part of GET /version this module reads.
type Version struct {
	Version    string `json:"Version"`
	APIVersion string `json:"ApiVersion"`
	Os         string `json:"Os"`
	Arch       string `json:"Arch"`
}

// Version is GET /version.
func (c *Client) Version(ctx context.Context) (*Version, error) {
	var v Version
	return &v, c.getJSON(ctx, "/version", &v)
}

// Info is the part of GET /info this module reads.
type Info struct {
	ID            string `json:"ID"`
	Name          string `json:"Name"`
	ServerVersion string `json:"ServerVersion"`
}

// Info is GET /info.
func (c *Client) Info(ctx context.Context) (*Info, error) {
	var i Info
	return &i, c.getJSON(ctx, "/info", &i)
}

func (c *Client) getJSON(ctx context.Context, path string, v any) error {
	b, err := c.get(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("dockerapi: %s: %w", path, err)
	}
	return nil
}

// maxBody bounds what a read takes from the daemon.
const maxBody = 4 << 20

func (c *Client) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, http.NoBody)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dockerapi: %s: %w", path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // a read-only body: everything wanted is read below
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("dockerapi: %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("dockerapi: %s: %s: %s", path, resp.Status, strings.TrimSpace(string(b)))
	}
	return b, nil
}
