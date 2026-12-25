// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package k3s

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// rewriteKubeconfig turns k3s's own kubeconfig, which names its "default"
// cluster at 127.0.0.1:6443 inside the container, into one entry named after
// the cluster at host:port, where this machine reaches it. The server's CA
// is kept, so TLS stays verified: host is in the certificate (--tls-san).
func rewriteKubeconfig(raw []byte, name, host string, port int) ([]byte, error) {
	if port == 0 {
		return nil, errors.New("the API server's port is not published")
	}
	cfg, err := clientcmd.Load(raw)
	if err != nil {
		return nil, err
	}
	cur, ok := cfg.Contexts[cfg.CurrentContext]
	if !ok {
		return nil, fmt.Errorf("no context %q", cfg.CurrentContext)
	}
	cl, ok := cfg.Clusters[cur.Cluster]
	user, uok := cfg.AuthInfos[cur.AuthInfo]
	if !ok || !uok {
		return nil, fmt.Errorf("context %q names a missing cluster or user", cfg.CurrentContext)
	}
	if cl.InsecureSkipTLSVerify || len(cl.CertificateAuthorityData) == 0 {
		return nil, errors.New("it does not verify the API server's certificate")
	}
	cl.Server = "https://" + net.JoinHostPort(host, strconv.Itoa(port))
	out := clientcmdapi.NewConfig()
	out.Clusters[name] = cl
	out.AuthInfos[name] = user
	out.Contexts[name] = &clientcmdapi.Context{Cluster: name, AuthInfo: name}
	out.CurrentContext = name
	return clientcmd.Write(*out)
}

// nodeReady reports nil once a node is Ready.
func nodeReady(ctx context.Context, c kubernetes.Interface) error {
	nodes, err := c.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, n := range nodes.Items {
		for _, cond := range n.Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
				return nil
			}
		}
	}
	return errors.New("no node is ready")
}
