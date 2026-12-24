// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package standins

import (
	"fmt"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// The pinned images, by digest.
const (
	redisVersion = "8.12.2"
	redisImage   = "docker.io/library/redis:8.12.2-alpine@sha256:7c001f908c1ff6b7cb87fabf75dce17abea4de0f4a4a1e26d94a43a7c2a4ddb2"
	redisPort    = 6379
	kafkaVersion = "4.4.0"
	kafkaImage   = "docker.io/apache/kafka:4.4.0@sha256:833b867a9585a141da455dc2b57431c65cbccb27f11c91f694444cca9f777e0f"
	kafkaPort    = 9092
	// kafkaUser is the SCRAM user a Kafka stand-in is made with.
	kafkaUser = "standin"
)

func tm(apiVersion, kind string) metav1.TypeMeta {
	return metav1.TypeMeta{APIVersion: apiVersion, Kind: kind}
}

func (a *standins) meta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: a.opts.Namespace}
}

func selector(name string) map[string]string {
	return map[string]string{"app.kubernetes.io/name": name, "app.kubernetes.io/part-of": addonName}
}

// workload is a one-replica Deployment and its Service for container c.
func (a *standins) workload(name string, port int32, c corev1.Container, volumes []corev1.Volume) []runtime.Object {
	replicas := int32(1)
	c.Ports = []corev1.ContainerPort{{Name: "service", ContainerPort: port}}
	c.ReadinessProbe = &corev1.Probe{
		ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(port)}},
		PeriodSeconds: 2,
	}
	return []runtime.Object{
		&appsv1.Deployment{
			TypeMeta:   tm("apps/v1", "Deployment"),
			ObjectMeta: a.meta(name),
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Selector: &metav1.LabelSelector{MatchLabels: selector(name)},
				Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: selector(name)},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{c}, Volumes: volumes},
				},
			},
		},
		&corev1.Service{
			TypeMeta:   tm("v1", "Service"),
			ObjectMeta: a.meta(name),
			Spec: corev1.ServiceSpec{
				Selector: selector(name),
				Ports: []corev1.ServicePort{
					{Name: "service", Port: port, TargetPort: intstr.FromInt32(port)},
				},
			},
		},
	}
}

func secretVolume(name, secret string) corev1.Volume {
	return corev1.Volume{
		Name:         name,
		VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret}},
	}
}

func secretEnv(name, secret, key string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key,
	}}}
}

func (a *standins) redis(r Redis) []runtime.Object {
	c := corev1.Container{
		Name:  "redis",
		Image: redisImage,
		Args:  []string{"--save", "", "--appendonly", "no"},
	}
	var volumes []corev1.Volume
	if r.TLS {
		c.Args = append(c.Args,
			"--port", "0", "--tls-port", fmt.Sprint(redisPort),
			"--tls-cert-file", "/tls/tls.crt", "--tls-key-file", "/tls/tls.key",
			"--tls-ca-cert-file", "/tls/ca.crt", "--tls-auth-clients", "no")
		c.VolumeMounts = []corev1.VolumeMount{{Name: "tls", MountPath: "/tls", ReadOnly: true}}
		volumes = append(volumes, secretVolume("tls", tlsSecret(r.Name)))
	}
	if r.Auth {
		// The kubelet expands $(VAR) in args from the container's env.
		c.Env = []corev1.EnvVar{secretEnv("REDIS_PASSWORD", authSecret(r.Name), "password")}
		c.Args = append(c.Args, "--requirepass", "$(REDIS_PASSWORD)")
	}
	return a.workload(r.Name, redisPort, c, volumes)
}

// kafkaConfig is a single node acting as broker and controller. The
// client listener is the only one off localhost.
func (a *standins) kafkaConfig(k Kafka) string {
	protocol := map[[2]bool]string{
		{false, false}: "PLAINTEXT", {true, false}: "SSL",
		{false, true}: "SASL_PLAINTEXT", {true, true}: "SASL_SSL",
	}[[2]bool{k.TLS, k.SCRAM}]
	lines := []string{
		"process.roles=broker,controller",
		"node.id=1",
		"controller.quorum.voters=1@localhost:9093",
		fmt.Sprintf("listeners=CLIENT://:%d,CONTROLLER://localhost:9093,REPLICATION://localhost:9094", kafkaPort),
		fmt.Sprintf(
			"advertised.listeners=CLIENT://%s:%d,REPLICATION://localhost:9094",
			hosts(k.Name, a.opts.Namespace)[0],
			kafkaPort,
		),
		"inter.broker.listener.name=REPLICATION",
		"controller.listener.names=CONTROLLER",
		"listener.security.protocol.map=CONTROLLER:PLAINTEXT,REPLICATION:PLAINTEXT,CLIENT:" + protocol,
		"log.dirs=/var/lib/kafka/data",
		"num.partitions=1",
		"offsets.topic.replication.factor=1",
		"transaction.state.log.replication.factor=1",
		"transaction.state.log.min.isr=1",
		"group.initial.rebalance.delay.ms=0",
		"auto.create.topics.enable=true",
	}
	if k.TLS {
		lines = append(lines,
			"listener.name.client.ssl.keystore.type=PEM",
			"listener.name.client.ssl.keystore.location=/etc/kafka/tls/keystore.pem",
			"listener.name.client.ssl.truststore.type=PEM",
			"listener.name.client.ssl.truststore.location=/etc/kafka/tls/ca.crt",
		)
	}
	if k.SCRAM {
		lines = append(
			lines,
			"sasl.enabled.mechanisms=SCRAM-SHA-512",
			"listener.name.client.sasl.enabled.mechanisms=SCRAM-SHA-512",
			"listener.name.client.scram-sha-512.sasl.jaas.config=org.apache.kafka.common.security.scram.ScramLoginModule required;",
		)
	}
	return strings.Join(lines, "\n") + "\n"
}

func (a *standins) kafka(k Kafka) []runtime.Object {
	format := `/opt/kafka/bin/kafka-storage.sh format --ignore-formatted -t "$(/opt/kafka/bin/kafka-storage.sh random-uuid)" -c /tmp/server.properties`
	c := corev1.Container{Name: "kafka", Image: kafkaImage}
	if k.SCRAM {
		format += ` --add-scram "SCRAM-SHA-512=[name=$KAFKA_USER,password=$KAFKA_PASSWORD]"`
		c.Env = []corev1.EnvVar{
			secretEnv("KAFKA_USER", authSecret(k.Name), "username"),
			secretEnv("KAFKA_PASSWORD", authSecret(k.Name), "password"),
		}
	}
	c.Command = []string{"/bin/sh", "-ec", "cp /etc/kafka/config/server.properties /tmp/server.properties\n" +
		format + "\nexec /opt/kafka/bin/kafka-server-start.sh /tmp/server.properties\n"}
	c.VolumeMounts = []corev1.VolumeMount{
		{Name: "config", MountPath: "/etc/kafka/config", ReadOnly: true},
		{Name: "data", MountPath: "/var/lib/kafka/data"},
	}
	volumes := []corev1.Volume{
		{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: k.Name},
		}}},
		{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}
	if k.TLS {
		c.VolumeMounts = append(c.VolumeMounts, corev1.VolumeMount{Name: "tls", MountPath: "/etc/kafka/tls", ReadOnly: true})
		volumes = append(volumes, secretVolume("tls", tlsSecret(k.Name)))
	}
	cm := &corev1.ConfigMap{
		TypeMeta:   tm("v1", "ConfigMap"),
		ObjectMeta: a.meta(k.Name),
		Data:       map[string]string{"server.properties": a.kafkaConfig(k)},
	}
	return append([]runtime.Object{cm}, a.workload(k.Name, kafkaPort, c, volumes)...)
}
