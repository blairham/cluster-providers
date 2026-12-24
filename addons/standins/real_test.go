// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package standins_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/blairham/cluster-providers/addons/standins"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/kind"
)

// clientImages run the checks: each stand-in's own image carries its client.
const (
	redisClient = "docker.io/library/redis:8.12.2-alpine@sha256:7c001f908c1ff6b7cb87fabf75dce17abea4de0f4a4a1e26d94a43a7c2a4ddb2"
	kafkaClient = "docker.io/apache/kafka:4.4.0@sha256:833b867a9585a141da455dc2b57431c65cbccb27f11c91f694444cca9f777e0f"
)

// TestRealStandinsOnKind installs a plain and a TLS-and-authenticated
// stand-in of each kind on a kind cluster and connects to each from a pod,
// as a workload would, with only what Endpoints reports.
func TestRealStandinsOnKind(t *testing.T) {
	if os.Getenv("CLUSTER_PROVIDERS_REAL_ADDONS") != "1" {
		t.Skip("set CLUSTER_PROVIDERS_REAL_ADDONS=1 to install the add-on on a real kind cluster")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KUBECONFIG", filepath.Join(home, "config"))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()

	p, err := kind.New(kind.Options{}, cluster.Settings{Owner: "conformance", StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	ref := cluster.Ref{Name: "cp-standins"}
	t.Cleanup(func() {
		if derr := p.Delete(context.WithoutCancel(t.Context()), ref); derr != nil {
			t.Errorf("cleanup: %v", derr)
		}
	})
	if _, err = p.Ensure(ctx, cluster.Request{Ref: ref}); err != nil {
		t.Fatal(err)
	}
	s, err := p.Open(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	opts := standins.Options{
		Owner: "conformance",
		Redis: []standins.Redis{{Name: "cache"}, {Name: "sessions", TLS: true, Auth: true}},
		Kafka: []standins.Kafka{{Name: "events"}, {Name: "audit", TLS: true, SCRAM: true}},
	}
	a := standins.New(opts)
	for range 2 {
		st, ierr := a.Install(ctx, s)
		if ierr != nil {
			t.Fatal(ierr)
		}
		if !st.Ready || len(st.Endpoints) != 4 {
			t.Fatalf("status = %+v", st)
		}
	}
	eps, err := standins.Endpoints(ctx, s, opts)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range eps {
		t.Run(e.Name, func(t *testing.T) {
			pod := checkPod(e)
			if out, perr := run(ctx, kube, pod); perr != nil {
				t.Fatalf("%v\n%s", perr, out)
			}
		})
	}

	if err = a.Uninstall(ctx, s); err != nil {
		t.Fatal(err)
	}
	st, err := a.Status(ctx, s)
	if err != nil || st.Installed {
		t.Errorf("after Uninstall: %+v, %v", st, err)
	}
	if ns, nerr := kube.CoreV1().
		Namespaces().
		Get(ctx, "standins", metav1.GetOptions{}); nerr == nil &&
		ns.DeletionTimestamp == nil {
		t.Error("the namespace the add-on made is still there")
	}
}

// checkPod connects to e the way a workload would: the CA from CASecret,
// credentials from AuthSecret.
func checkPod(e standins.Endpoint) *corev1.Pod {
	host, port, _ := strings.Cut(e.Address, ":")
	c := corev1.Container{Name: "check"}
	var volumes []corev1.Volume
	if e.TLS {
		c.VolumeMounts = []corev1.VolumeMount{{Name: "ca", MountPath: "/ca"}}
		volumes = []corev1.Volume{
			{Name: "ca", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: e.CASecret}}},
		}
	}
	env := func(name, key string) corev1.EnvVar {
		return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: e.AuthSecret}, Key: key,
		}}}
	}
	switch e.Kind {
	case "redis":
		c.Image = redisClient
		args := "redis-cli -h " + host + " -p " + port
		if e.TLS {
			args += " --tls --cacert /ca/ca.crt"
		}
		if e.AuthSecret != "" {
			c.Env = []corev1.EnvVar{env("REDISCLI_AUTH", "password")}
		}
		c.Command = []string{"/bin/sh", "-ec", `test "$(` + args + ` PING)" = PONG
` + args + ` SET k v >/dev/null
test "$(` + args + ` GET k)" = v`}
	case "kafka":
		c.Image = kafkaClient
		props := ""
		protocol := map[[2]bool]string{{false, false}: "PLAINTEXT", {true, false}: "SSL", {false, true}: "SASL_PLAINTEXT", {true, true}: "SASL_SSL"}[[2]bool{e.TLS, e.AuthSecret != ""}]
		props += "security.protocol=" + protocol + "\n"
		if e.TLS {
			props += "ssl.truststore.type=PEM\nssl.truststore.location=/ca/ca.crt\n"
		}
		if e.AuthSecret != "" {
			c.Env = []corev1.EnvVar{env("KAFKA_USER", "username"), env("KAFKA_PASSWORD", "password")}
			props += "sasl.mechanism=SCRAM-SHA-512\n" +
				`sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required username="$KAFKA_USER" password="$KAFKA_PASSWORD";` + "\n"
		}
		bin, flags := "/opt/kafka/bin/", " --bootstrap-server "+e.Address+" --command-config /tmp/client.properties"
		c.Command = []string{"/bin/sh", "-ec", "cat > /tmp/client.properties <<EOF\n" + props + "EOF\n" +
			bin + "kafka-topics.sh" + flags + " --create --topic check --partitions 1 --replication-factor 1\n" +
			bin + "kafka-topics.sh" + flags + " --list | grep -qx check"}
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "check-" + e.Name + "-", Namespace: "standins"},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			Containers:    []corev1.Container{c},
			Volumes:       volumes,
		},
	}
}

// run creates the pod, waits for it to finish, and returns its log.
func run(ctx context.Context, kube kubernetes.Interface, pod *corev1.Pod) (string, error) {
	pods := kube.CoreV1().Pods(pod.Namespace)
	pod, err := pods.Create(ctx, pod, metav1.CreateOptions{})
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Minute)
	defer cancel()
	for {
		got, gerr := pods.Get(ctx, pod.Name, metav1.GetOptions{})
		if gerr != nil {
			return "", gerr
		}
		if got.Status.Phase == corev1.PodSucceeded || got.Status.Phase == corev1.PodFailed {
			raw, _ := pods.GetLogs(pod.Name, &corev1.PodLogOptions{}).DoRaw(context.WithoutCancel(ctx))
			if got.Status.Phase == corev1.PodFailed {
				return string(raw), &failed{pod: pod.Name}
			}
			return string(raw), nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

type failed struct{ pod string }

func (f *failed) Error() string { return "pod " + f.pod + " failed" }
