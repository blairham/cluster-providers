// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package prometheus

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/blairham/stack-spec/engine"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/internal/apply"
	"github.com/blairham/cluster-providers/internal/session"
)

func TestObjects(t *testing.T) {
	p := newProm(t, Options{Owner: "me", ScrapeInterval: 7 * time.Second})
	objs, err := p.objects()
	if err != nil {
		t.Fatal(err)
	}
	withNS, err := p.all(t.Context(), &apply.Client{Kube: fake.NewClientset()})
	if err != nil {
		t.Fatal(err)
	}
	if withNS[0].GetKind() != "Namespace" || withNS[0].GetName() != "prometheus" {
		t.Errorf("the namespace is not first, so it would not be removed last: %v", withNS[0].GetName())
	}
	var all strings.Builder
	for _, o := range objs {
		b, _ := o.MarshalJSON()
		all.Write(b)
		if o.GetNamespace() == "" && o.GetKind() != "Namespace" && !strings.HasSuffix(o.GetName(), "-prometheus") {
			t.Errorf("cluster-scoped %s %q is not named for the namespace", o.GetKind(), o.GetName())
		}
	}
	for _, want := range []string{"scrape_interval: 7s", image, "/proxy/metrics/cadvisor", `"medium":"Memory"`} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("objects lack %q", want)
		}
	}
}

func TestOptionsAreChecked(t *testing.T) {
	called := false
	p := newProm(t, Options{})
	p.client = func(context.Context, cluster.Session) (*apply.Client, error) {
		called = true
		return nil, errors.New("no")
	}
	if _, err := p.Install(t.Context(), nil); !errors.Is(err, cluster.ErrNoOwner) {
		t.Errorf("no owner: %v", err)
	}
	if called {
		t.Error("an invalid add-on reached the cluster")
	}
	if newProm(t, Options{Owner: "me", ScrapeInterval: time.Millisecond}).check() == nil {
		t.Error("a sub-second scrape interval was accepted")
	}
}

func TestALayeredClusterInstallsOnTheHost(t *testing.T) {
	host := session.New(engine.Cluster{Name: "host"}, nil, cluster.Capabilities{})
	vc := session.New(engine.Cluster{Name: "vc"}, nil, cluster.Capabilities{Layered: true}, session.WithHost(host, nil))
	if target(vc) != host {
		t.Error("a layered cluster's add-on does not go to the host")
	}
	if target(host) != host {
		t.Error("a plain cluster's add-on goes elsewhere")
	}
}

func deployment(labels map[string]string, available int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prometheus", Labels: labels},
		Status:     appsv1.DeploymentStatus{UpdatedReplicas: available, AvailableReplicas: available},
	}
}

func TestStatusAndOwnership(t *testing.T) {
	p := newProm(t, Options{Owner: "me"})
	mine := p.labels()
	mine["app.kubernetes.io/version"] = Version()

	st, err := p.status(t.Context(), &apply.Client{Kube: fake.NewClientset()})
	if err != nil || st.Installed {
		t.Errorf("nothing installed: %+v, %v", st, err)
	}

	c := &apply.Client{Kube: fake.NewClientset(deployment(mine, 1))}
	st, err = p.status(t.Context(), c)
	if err != nil || !st.Installed || !st.Ready || st.Version != Version() || len(st.Endpoints) != 1 ||
		st.Endpoints[0].Port != port {
		t.Errorf("ready: %+v, %v", st, err)
	}
	if err = p.refuseForeign(t.Context(), c); err != nil {
		t.Errorf("its own server refused: %v", err)
	}

	c = &apply.Client{Kube: fake.NewClientset(deployment(apply.Labels("them", name), 1))}
	if err = p.refuseForeign(t.Context(), c); !errors.Is(err, cluster.ErrNotOwned) {
		t.Errorf("another owner's server: %v, want ErrNotOwned", err)
	}
	if st, _ = p.status(t.Context(), c); st.Installed {
		t.Error("another owner's server reported as installed")
	}
}

func TestQueryPath(t *testing.T) {
	if got := QueryPath(Options{}); got != "/api/v1/namespaces/prometheus/services/prometheus:9090/proxy/api/v1/query" {
		t.Errorf("QueryPath = %q", got)
	}
}

func newProm(t *testing.T, o Options) *prom {
	t.Helper()
	p, ok := New(o).(*prom)
	if !ok {
		t.Fatalf("New returned %T", New(o))
	}
	return p
}
