// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"fmt"

	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// InsecureError means a kubeconfig asked to skip TLS verification, which is
// never done.
type InsecureError struct {
	// Host is the server the kubeconfig names.
	Host string
}

func (e *InsecureError) Error() string {
	return fmt.Sprintf("kube: the kubeconfig for %s skips TLS verification; refusing it", e.Host)
}

// FromKubeconfig returns a REST config for the current context of a
// kubeconfig. Nothing but the bytes given is read. It refuses a kubeconfig
// that skips TLS verification with an [*InsecureError], allows an exec
// credential plugin, and drops the server's warnings.
func FromKubeconfig(b []byte) (*rest.Config, error) {
	cfg, err := clientcmd.RESTConfigFromKubeConfig(b)
	if err != nil {
		return nil, fmt.Errorf("kube: reading the kubeconfig: %w", err)
	}
	if cfg.Insecure {
		return nil, &InsecureError{Host: cfg.Host}
	}
	cfg.WarningHandler = rest.NoWarnings{}
	return cfg, nil
}
