// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kubetest is a fake API server for this module's tests: it answers
// the reads providers make (the kube-system namespace, IngressClasses,
// version, nodes) over TLS, and writes a kubeconfig that reaches it with its
// CA verified. Tests use it so they need no cluster and no docker.
package kubetest

import (
	"encoding/base64"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Routes are the fake server's answers by path. [DefaultRoutes] returns a
// fresh copy of the usual ones.
type Routes map[string]string

// DefaultRoutes returns the usual answers: kube-system's UID is uid,
// "nginx" is the default IngressClass, "standard" the default of two
// StorageClasses, the version is v1.33.0, and there are two nodes, "cp"
// (control-plane, in zone-a) and "worker" (in zone-b).
func DefaultRoutes(uid string) Routes {
	return Routes{
		"/api/v1/namespaces/kube-system": `{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"kube-system","uid":"` + uid + `"}}`,
		"/apis/networking.k8s.io/v1/ingressclasses": `{"kind":"IngressClassList","apiVersion":"networking.k8s.io/v1","items":[
			{"metadata":{"name":"other"}},
			{"metadata":{"name":"nginx","annotations":{"ingressclass.kubernetes.io/is-default-class":"true"}}}]}`,
		"/apis/storage.k8s.io/v1/storageclasses": `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[
			{"metadata":{"name":"standard","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}},"provisioner":"example.dev/local"},
			{"metadata":{"name":"fast"},"provisioner":"example.dev/local"}]}`,
		"/version": `{"major":"1","minor":"33","gitVersion":"v1.33.0"}`,
		"/api/v1/nodes": `{"kind":"NodeList","apiVersion":"v1","items":[
			{"metadata":{"name":"worker","labels":{"node-role.kubernetes.io/worker":"","topology.kubernetes.io/zone":"zone-b"}}},
			{"metadata":{"name":"cp","labels":{"node-role.kubernetes.io/control-plane":"","topology.kubernetes.io/zone":"zone-a"}}}]}`,
	}
}

// Server is a running fake API server.
type Server struct {
	*httptest.Server
}

// Start starts a fake API server answering routes; it stops when t ends.
func Start(t *testing.T, routes Routes) *Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write([]byte(body)); err != nil {
			t.Errorf("fake API server: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return &Server{Server: srv}
}

// CAPEM returns the server's CA certificate, PEM-encoded.
func (s *Server) CAPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
}

// Kubeconfig returns a kubeconfig with one context, name, that reaches the
// server with its CA inlined and a bearer token.
func (s *Server) Kubeconfig(name string) []byte {
	return []byte(`apiVersion: v1
kind: Config
current-context: ` + name + `
clusters:
- name: ` + name + `
  cluster: {server: "` + s.URL + `", certificate-authority-data: ` + base64.StdEncoding.EncodeToString(s.CAPEM()) + `}
users:
- name: ` + name + `
  user: {token: test-token}
contexts:
- {name: ` + name + `, context: {cluster: ` + name + `, user: ` + name + `}}
`)
}
