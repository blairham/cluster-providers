// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package dockertest is a fake Docker daemon for tests: the ping, version
// and info endpoints, on a unix socket or over TLS that requires a client
// certificate.
package dockertest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/blairham/stack-spec/engine"
)

// Daemon is a running fake daemon.
type Daemon struct {
	// Endpoint reaches it.
	Endpoint engine.DockerEndpoint
	// ID and Version are what /info and /version report.
	ID, Version string
	// Requests counts the requests it served.
	Requests atomic.Int64
}

func (d *Daemon) handler() http.Handler {
	mux := http.NewServeMux()
	// A write that fails is a client that went away: the client's side of
	// the test reports it.
	mux.HandleFunc("GET /_ping", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("OK")) //nolint:errcheck // see above
	})
	mux.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{ //nolint:errcheck // see above
			"Version": d.Version, "ApiVersion": "1.47", "Os": "linux", "Arch": "amd64",
		})
	})
	mux.HandleFunc("GET /info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{ //nolint:errcheck // see above
			"ID": d.ID, "Name": "fake-daemon", "ServerVersion": d.Version,
		})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.Requests.Add(1)
		mux.ServeHTTP(w, r)
	})
}

// Unix starts a daemon on a unix socket, stopped when the test ends. The
// socket lives in a short directory of its own, since a socket path is
// limited to about a hundred bytes.
func Unix(t *testing.T) *Daemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "dk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rerr := os.RemoveAll(dir); rerr != nil {
			t.Errorf("removing the socket directory: %v", rerr)
		}
	})
	sock := filepath.Join(dir, "d.sock")
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	d := &Daemon{ID: "daemon-unix", Version: "27.0.0"}
	srv := &httptest.Server{Listener: l, Config: &http.Server{Handler: d.handler(), ReadHeaderTimeout: time.Minute}}
	srv.Start()
	t.Cleanup(srv.Close)
	d.Endpoint = engine.DockerEndpoint{Host: "unix://" + sock}
	return d
}

// TLS starts a daemon on tcp with TLS that requires a client certificate
// its CA signed, and returns an endpoint with that CA and a client pair.
func TLS(t *testing.T) *Daemon {
	t.Helper()
	ca, caKey := certificate(t, nil, nil, "fake daemon CA", true)
	server, serverKey := certificate(t, ca, caKey, "127.0.0.1", false)
	client, clientKey := certificate(t, ca, caKey, "client", false)
	pair, err := tls.X509KeyPair(certPEM(server), keyPEM(t, serverKey))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	d := &Daemon{ID: "daemon-tls", Version: "27.1.0"}
	srv := httptest.NewUnstartedServer(d.handler())
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{pair}, ClientCAs: pool,
		ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS12,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	d.Endpoint = engine.DockerEndpoint{
		Host: "tcp://" + srv.Listener.Addr().String(),
		TLS:  &engine.DockerTLS{CA: certPEM(ca), Cert: certPEM(client), Key: keyPEM(t, clientKey)},
	}
	return d
}

func certPEM(c *x509.Certificate) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})
}

func keyPEM(t *testing.T, k *ecdsa.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
}

// certificate makes a certificate for name, signed by parent (self-signed
// when nil), and returns it with its key.
func certificate(
	t *testing.T, parent *x509.Certificate, parentKey *ecdsa.PrivateKey, name string, isCA bool,
) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	if ip := net.ParseIP(name); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	}
	if isCA {
		tmpl.IsCA, tmpl.BasicConstraintsValid = true, true
		tmpl.KeyUsage |= x509.KeyUsageCertSign
	}
	signer, signerKey := parent, parentKey
	if signer == nil {
		signer, signerKey = tmpl, key
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, signer, &key.PublicKey, signerKey)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert, key
}
