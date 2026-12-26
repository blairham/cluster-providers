// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package existing_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/existing"
)

// apiServer is a fake API server answering the few reads the provider
// makes, over TLS with its own CA.
func apiServer(t *testing.T) *httptest.Server {
	t.Helper()
	routes := map[string]string{
		"/api/v1/namespaces/kube-system": `{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"kube-system","uid":"uid-1"}}`,
		"/apis/networking.k8s.io/v1/ingressclasses": `{"kind":"IngressClassList","apiVersion":"networking.k8s.io/v1","items":[
			{"metadata":{"name":"other"}},
			{"metadata":{"name":"nginx","annotations":{"ingressclass.kubernetes.io/is-default-class":"true"}}}]}`,
		// Two marked default: the API server gives a claim the newer.
		"/apis/storage.k8s.io/v1/storageclasses": `{"kind":"StorageClassList","apiVersion":"storage.k8s.io/v1","items":[
			{"metadata":{"name":"standard","creationTimestamp":"2026-01-01T00:00:00Z","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}},"provisioner":"example.dev/local"},
			{"metadata":{"name":"slow","creationTimestamp":"2026-09-01T00:00:00Z"},"provisioner":"example.dev/local"},
			{"metadata":{"name":"fast","creationTimestamp":"2026-06-01T00:00:00Z","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}},"provisioner":"example.dev/local"}]}`,
		"/version": `{"major":"1","minor":"33","gitVersion":"v1.33.0"}`,
		"/api/v1/nodes": `{"kind":"NodeList","apiVersion":"v1","items":[
			{"metadata":{"name":"worker","labels":{"node-role.kubernetes.io/worker":"","topology.kubernetes.io/zone":"zone-b"}}},
			{"metadata":{"name":"cp","labels":{"node-role.kubernetes.io/control-plane":"","topology.kubernetes.io/zone":"zone-a"}}}]}`,
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fixture writes a kubeconfig with these contexts: "dev" (current; the CA
// as a file beside the kubeconfig, by relative path), "other" (same server,
// inline CA), "wrong-ca" (another CA) and "insecure" (skip-verify). It points
// HOME and KUBECONFIG at a stray kubeconfig, so any read of them shows.
func fixture(t *testing.T) (path string, orig []byte) {
	t.Helper()
	srv := apiServer(t)
	dir := t.TempDir()
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(filepath.Join(dir, "ca.crt"), caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	// Every httptest server shares one built-in certificate, so another
	// server's would be the same CA. Make a genuinely different one.
	otherCA := selfSignedCA(t)
	if bytes.Equal(otherCA, caPEM) {
		t.Fatal("the other CA is the server's own")
	}

	b64 := base64.StdEncoding.EncodeToString
	kc := `apiVersion: v1
kind: Config
current-context: dev
clusters:
- name: dev
  cluster: {server: "` + srv.URL + `", certificate-authority: ca.crt}
- name: other
  cluster: {server: "` + srv.URL + `", certificate-authority-data: ` + b64(caPEM) + `}
- name: wrong-ca
  cluster: {server: "` + srv.URL + `", certificate-authority-data: ` + b64(otherCA) + `}
- name: insecure
  cluster: {server: "` + srv.URL + `", insecure-skip-tls-verify: true}
users:
- name: u
  user: {token: secret-token}
contexts:
- {name: dev, context: {cluster: dev, user: u}}
- {name: other, context: {cluster: other, user: u}}
- {name: wrong-ca, context: {cluster: wrong-ca, user: u}}
- {name: insecure, context: {cluster: insecure, user: u}}
`
	path = filepath.Join(dir, "config")
	if err := os.WriteFile(path, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}

	stray := t.TempDir()
	strayKC := filepath.Join(stray, "config")
	if err := os.WriteFile(strayKC, []byte("apiVersion: v1\nkind: Config\ncurrent-context: stray\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", stray)
	t.Setenv("KUBECONFIG", strayKC)
	return path, []byte(kc)
}

func selfSignedCA(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "another CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func open(t *testing.T, path string) cluster.Provider {
	t.Helper()
	reg := cluster.NewRegistry()
	if err := reg.Register(existing.Driver()); err != nil {
		t.Fatal(err)
	}
	p, err := reg.Open(t.Context(), existing.Name(), &existing.Options{Kubeconfig: path}, cluster.Settings{Owner: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func unchanged(t *testing.T, path string, orig []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, orig) {
		t.Error("the kubeconfig file was changed")
	}
}

func TestLookupReadsTheCurrentContextAndTheCluster(t *testing.T) {
	path, orig := fixture(t)
	info, err := open(t, path).Lookup(t.Context(), cluster.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if info.Ref.Name != "dev" || info.Provider != "existing" || info.ID != "uid-1" {
		t.Errorf("info = %+v, want context dev, provider existing, ID uid-1", info)
	}
	if info.Owner != "" || info.Created {
		t.Errorf("an existing cluster reported as owned or created: %+v", info)
	}
	if info.Capabilities.IngressClass != "nginx" {
		t.Errorf("IngressClass = %q, want the default class nginx", info.Capabilities.IngressClass)
	}
	if c := info.Capabilities; !slices.Equal(c.StorageClasses, []string{"fast", "slow", "standard"}) ||
		c.DefaultStorageClass != "fast" || !slices.Equal(c.Zones, []string{"zone-a", "zone-b"}) {
		t.Errorf(
			"storage %q (default %q), zones %q; want fast, slow, standard (default fast, the newer default) and zone-a, zone-b",
			c.StorageClasses,
			c.DefaultStorageClass,
			c.Zones,
		)
	}
	unchanged(t, path, orig)
}

func TestLookupOfAMissingContextIsNotFoundAndChangesNothing(t *testing.T) {
	path, orig := fixture(t)
	_, err := open(t, path).Lookup(t.Context(), cluster.Ref{Name: "nope"})
	var nf *cluster.NotFoundError
	if !errors.As(err, &nf) || nf.Ref.Name != "nope" {
		t.Errorf("got %v, want a *NotFoundError for nope", err)
	}
	unchanged(t, path, orig)
}

func TestEnsureReturnsAnExistingContextAndCannotCreate(t *testing.T) {
	path, _ := fixture(t)
	p := open(t, path)
	info, err := p.Ensure(t.Context(), cluster.Request{Ref: cluster.Ref{Name: "other"}})
	if err != nil || info.Ref.Name != "other" {
		t.Errorf("Ensure(other) = %+v, %v", info, err)
	}
	if _, err := p.Ensure(
		t.Context(),
		cluster.Request{Ref: cluster.Ref{Name: "nope"}},
	); !errors.Is(
		err,
		cluster.ErrUnsupported,
	) {
		t.Errorf("Ensure of a missing context: %v, want ErrUnsupported", err)
	}
}

func TestDeleteRefusesEveryClusterAndIgnoresAMissingOne(t *testing.T) {
	path, orig := fixture(t)
	p := open(t, path)
	if err := p.Delete(t.Context(), cluster.Ref{Name: "dev"}); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("Delete(dev) = %v, want ErrNotOwned", err)
	}
	if err := p.Delete(t.Context(), cluster.Ref{Name: "nope"}); err != nil {
		t.Errorf("Delete of a missing context = %v, want nil", err)
	}
	unchanged(t, path, orig)
}

func TestOpenHandsOutOneSelfContainedContext(t *testing.T) {
	path, orig := fixture(t)
	sess, err := open(t, path).Open(t.Context(), cluster.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cerr := sess.Close(); cerr != nil {
			t.Error(cerr)
		}
	}()
	if c := sess.Cluster(); c.Provider != "existing" || c.Name != "dev" || c.ID != "uid-1" {
		t.Errorf("Cluster() = %+v", c)
	}
	if _, ok := sess.Host(); ok || sess.Names() != nil {
		t.Error("an existing cluster reported a host")
	}

	kc, err := sess.Kubeconfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := clientcmd.Load(kc)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Contexts) != 1 || cfg.CurrentContext != "dev" {
		t.Errorf("kubeconfig holds %d contexts, current %q; want dev alone", len(cfg.Contexts), cfg.CurrentContext)
	}
	for _, c := range cfg.Clusters {
		if c.CertificateAuthority != "" || len(c.CertificateAuthorityData) == 0 {
			t.Errorf("the CA was not inlined: file %q, %d bytes", c.CertificateAuthority, len(c.CertificateAuthorityData))
		}
	}

	// The handed-out kubeconfig reaches the cluster with TLS verified.
	rc, err := cluster.RESTConfig(t.Context(), sess)
	if err != nil {
		t.Fatal(err)
	}
	c, err := kubernetes.NewForConfig(rc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Discovery().ServerVersion(); err != nil {
		t.Errorf("the session's kubeconfig cannot reach the server: %v", err)
	}
	unchanged(t, path, orig)
}

func TestTLSIsVerified(t *testing.T) {
	path, _ := fixture(t)
	p := open(t, path)
	_, err := p.Open(t.Context(), cluster.Ref{Name: "wrong-ca"})
	var unknownAuthority x509.UnknownAuthorityError
	if !errors.As(err, &unknownAuthority) {
		t.Errorf("a server signed by another CA: %v, want an unknown-authority error", err)
	}
	if _, err := p.Open(t.Context(), cluster.Ref{Name: "insecure"}); !errors.Is(err, cluster.ErrInsecure) {
		t.Errorf("skip-verify: %v, want ErrInsecure", err)
	}
}

func TestDescribeAddsVersionAndNodes(t *testing.T) {
	path, _ := fixture(t)
	d, err := open(t, path).Describe(t.Context(), cluster.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	if d.Version != "v1.33.0" || !strings.HasPrefix(d.Server, "https://127.0.0.1") {
		t.Errorf("version %q, server %q", d.Version, d.Server)
	}
	if len(d.Nodes) != 2 || d.Nodes[0].Name != "cp" || strings.Join(d.Nodes[0].Roles, ",") != "control-plane" {
		t.Errorf("nodes = %+v, want cp (control-plane) then worker", d.Nodes)
	}
	if strings.Contains(strings.Join([]string{d.Server, d.Version}, ""), "secret-token") {
		t.Error("the description carries the credential")
	}
}

func TestOptionsAreChecked(t *testing.T) {
	for _, o := range []existing.Options{{}, {Kubeconfig: "relative/config"}} {
		var bad *cluster.OptionsError
		if _, err := existing.New(o); !errors.As(err, &bad) {
			t.Errorf("New(%+v) = %v, want an *OptionsError", o, err)
		}
	}
	reg := cluster.NewRegistry()
	if err := reg.Register(existing.Driver()); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Open(
		t.Context(),
		"existing",
		&existing.Options{Kubeconfig: "/x"},
		cluster.Settings{},
	); !errors.Is(
		err,
		cluster.ErrNoOwner,
	) {
		t.Errorf("no owner: %v, want ErrNoOwner", err)
	}
}

func TestTheContextOptionIsUsedWhenTheRefNamesNone(t *testing.T) {
	path, _ := fixture(t)
	reg := cluster.NewRegistry()
	if err := reg.Register(existing.Driver()); err != nil {
		t.Fatal(err)
	}
	p, err := reg.Open(
		t.Context(),
		existing.Name(),
		&existing.Options{Kubeconfig: path, Context: "nope"},
		cluster.Settings{Owner: "test"},
	)
	if err != nil {
		t.Fatal(err)
	}
	var nf *cluster.NotFoundError
	if _, err = p.Lookup(t.Context(), cluster.Ref{}); !errors.As(err, &nf) || nf.Ref.Name != "nope" {
		t.Errorf("an empty ref: %v, want the option's context, nope, not found", err)
	}
	info, err := p.Lookup(t.Context(), cluster.Ref{Name: "dev"})
	if err != nil || info.Ref.Name != "dev" {
		t.Errorf("a ref that names a context: %+v, %v; want dev, over the option", info, err)
	}
}
