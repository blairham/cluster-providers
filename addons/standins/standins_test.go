// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package standins

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/apply"
)

func newStandins(t *testing.T, o Options) *standins {
	t.Helper()
	a, ok := New(o).(*standins)
	if !ok {
		t.Fatal("New did not return the add-on")
	}
	return a
}

func all() Options {
	return Options{
		Owner: "me",
		Redis: []Redis{{Name: "cache"}, {Name: "sessions", TLS: true, Auth: true}},
		Kafka: []Kafka{{Name: "events"}, {Name: "audit", TLS: true, SCRAM: true}},
	}
}

func TestOptionsAreChecked(t *testing.T) {
	if err := (Options{}).withDefaults().check(); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v", err)
	}
	var bad *cluster.OptionsError
	o := Options{Owner: "me", Redis: []Redis{{Name: "Bad_Name"}, {Name: "x"}}, Kafka: []Kafka{{Name: "x"}}}
	if err := o.check(); !errors.As(err, &bad) || len(bad.Problems) != 2 {
		t.Errorf("bad names: %v, want two problems", err)
	}
}

func TestPKI(t *testing.T) {
	now := time.Now()
	caCert, caKey, err := newCA(now)
	if err != nil {
		t.Fatal(err)
	}
	cert, key, err := newLeaf(now, caCert, caKey, hosts("audit", "standins"))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCert)
	b, _ := pem.Decode(cert)
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"audit.standins.svc", "audit", "audit.standins.svc.cluster.local"} {
		if _, err = leaf.Verify(x509.VerifyOptions{DNSName: h, Roots: pool}); err != nil {
			t.Errorf("verifying as %s: %v", h, err)
		}
	}
	if kb, _ := pem.Decode(key); kb == nil || kb.Type != "PRIVATE KEY" {
		t.Error("the key is not PKCS#8 PEM, which a PEM keystore needs")
	}
	otherCA, _, err := newCA(now)
	if err != nil {
		t.Fatal(err)
	}
	other := x509.NewCertPool()
	other.AppendCertsFromPEM(otherCA)
	if _, err = leaf.Verify(x509.VerifyOptions{DNSName: "audit", Roots: other}); err == nil {
		t.Error("the leaf verifies against another CA: the check cannot fail")
	}
}

func TestObjects(t *testing.T) {
	a := newStandins(t, all())
	objs, err := a.objects()
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(objs))
	text := map[string]string{}
	for _, o := range objs {
		got = append(got, o.GetKind()+"/"+o.GetName())
		b, _ := o.MarshalJSON()
		text[o.GetKind()+"/"+o.GetName()] = string(b)
	}
	for _, want := range []string{"Deployment/cache", "Service/cache", "Deployment/sessions", "ConfigMap/events", "Deployment/audit", "Service/audit"} {
		if !strings.Contains(strings.Join(got, " "), want) {
			t.Errorf("no %s among %v", want, got)
		}
	}
	if s := text["Deployment/cache"]; strings.Contains(s, "--tls-port") || strings.Contains(s, "requirepass") {
		t.Error("the plain Redis has TLS or a password")
	}
	s := text["Deployment/sessions"]
	for _, want := range []string{"--tls-port", "--port\",\"0", "--requirepass\",\"$(REDIS_PASSWORD)", "sessions-auth", "sessions-tls", redisImage} {
		if !strings.Contains(s, want) {
			t.Errorf("the TLS and auth Redis lacks %s", want)
		}
	}
	plain, secure := text["ConfigMap/events"], text["ConfigMap/audit"]
	if !strings.Contains(plain, "CLIENT:PLAINTEXT") || strings.Contains(plain, "ssl.keystore") {
		t.Error("the plain Kafka is not plaintext")
	}
	for _, want := range []string{"CLIENT:SASL_SSL", "keystore.type=PEM", "SCRAM-SHA-512", "advertised.listeners=CLIENT://audit.standins.svc:9092"} {
		if !strings.Contains(secure, want) {
			t.Errorf("the TLS and SCRAM Kafka config lacks %s", want)
		}
	}
	if !strings.Contains(text["Deployment/audit"], "--add-scram") {
		t.Error("the SCRAM user is not added at format time")
	}
}

func TestSecretsAreMadeOnceAndKept(t *testing.T) {
	kube := fake.NewClientset()
	a := newStandins(t, all())
	if err := a.secrets(t.Context(), kube); err != nil {
		t.Fatal(err)
	}
	get := func(name string) *corev1.Secret {
		s, err := kube.CoreV1().Secrets("standins").Get(t.Context(), name, metav1.GetOptions{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !apply.Carries(s.Labels, a.labels()) {
			t.Errorf("%s is not labeled", name)
		}
		return s
	}
	ca, tlsSec, auth := get(caSecret), get(tlsSecret("audit")), get(authSecret("audit"))
	if _, ok := get(caCertSecret).Data["ca.key"]; ok {
		t.Error("the clients' CA secret holds the key")
	}
	if string(auth.Data["username"]) != kafkaUser || len(auth.Data["password"]) < 20 {
		t.Errorf("Kafka credentials = %q", auth.Data)
	}
	if first, _ := pem.Decode(tlsSec.Data["keystore.pem"]); first == nil || first.Type != "PRIVATE KEY" {
		t.Error("the keystore does not start with the key")
	}
	if _, err := kube.CoreV1().Secrets("standins").Get(t.Context(), tlsSecret("cache"), metav1.GetOptions{}); err == nil {
		t.Error("a plain stand-in got a certificate")
	}

	if err := a.secrets(t.Context(), kube); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(get(caSecret).Data["ca.key"], ca.Data["ca.key"]) ||
		!bytes.Equal(get(authSecret("audit")).Data["password"], auth.Data["password"]) {
		t.Error("a second Install changed generated material")
	}
}

func TestAnotherOwnersSecretIsRefused(t *testing.T) {
	kube := fake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: authSecret("cache"), Namespace: "standins", Labels: apply.Labels("them", addonName),
	}})
	a := newStandins(t, Options{Owner: "me", Redis: []Redis{{Name: "cache", Auth: true}}})
	if err := a.secrets(t.Context(), kube); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("got %v, want ErrNotOwned", err)
	}
}

func TestAnExistingNamespaceIsUsedNotOwned(t *testing.T) {
	a := newStandins(t, Options{Owner: "me", Namespace: "apps"})
	objs, err := a.namespace(
		t.Context(),
		fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "apps"}}),
	)
	if err != nil || objs != nil {
		t.Errorf("an unlabeled namespace would be applied or removed: %v, %v", objs, err)
	}
	objs, err = a.namespace(t.Context(), fake.NewClientset())
	if err != nil || len(objs) != 1 {
		t.Errorf("a missing namespace is not made: %v, %v", objs, err)
	}
}

func TestEndpoints(t *testing.T) {
	o := all().withDefaults()
	labels := apply.Labels("me", addonName)
	svc := func(name string, l map[string]string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "standins", Labels: l}}
	}
	kube := fake.NewClientset(svc("cache", labels), svc("audit", labels), svc("events", apply.Labels("them", addonName)))
	got, err := endpoints(t.Context(), kube, o)
	if err != nil {
		t.Fatal(err)
	}
	want := []Endpoint{
		{Name: "cache", Kind: "redis", Address: "cache.standins.svc:6379"},
		{
			Name:       "audit",
			Kind:       "kafka",
			Address:    "audit.standins.svc:9092",
			TLS:        true,
			CASecret:   caCertSecret,
			AuthSecret: "audit-auth",
		},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf(
			"endpoints = %+v,\nwant %+v (not sessions, which is missing, or events, which is another owner's)",
			got,
			want,
		)
	}
}
