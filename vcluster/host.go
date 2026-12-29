// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package vcluster

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/restmapper"

	"github.com/blairham/cluster-providers/cluster"
)

// fieldManager names this module's server-side applies.
const fieldManager = "cluster-providers"

// hostClient is what the provider does on the host, so tests can stand in
// for the dynamic parts.
type hostClient struct {
	kube kubernetes.Interface
	// apply server-side applies obj, in its namespace when it is
	// namespaced.
	apply func(ctx context.Context, obj *unstructured.Unstructured) error
	// removeClusterScoped deletes the live copy of obj when obj is
	// cluster-scoped and the live copy carries every one of labels.
	removeClusterScoped func(ctx context.Context, obj *unstructured.Unstructured, labels map[string]string) error
}

func realClients(ctx context.Context, host cluster.Session) (*hostClient, error) {
	cfg, err := cluster.RESTConfig(ctx, host)
	if err != nil {
		return nil, err
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("vcluster: the host client: %w", err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("vcluster: the host client: %w", err)
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("vcluster: the host client: %w", err)
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(dc))
	resource := func(obj *unstructured.Unstructured) (dynamic.ResourceInterface, bool, error) {
		gvk := obj.GroupVersionKind()
		m, merr := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if merr != nil {
			return nil, false, merr
		}
		if m.Scope.Name() == meta.RESTScopeNameNamespace {
			return dyn.Resource(m.Resource).Namespace(obj.GetNamespace()), true, nil
		}
		return dyn.Resource(m.Resource), false, nil
	}
	return &hostClient{
		kube: kube,
		apply: func(ctx context.Context, obj *unstructured.Unstructured) error {
			r, _, rerr := resource(obj)
			if rerr != nil {
				return rerr
			}
			_, rerr = r.Apply(ctx, obj.GetName(), obj, metav1.ApplyOptions{FieldManager: fieldManager, Force: true})
			return rerr
		},
		removeClusterScoped: func(ctx context.Context, obj *unstructured.Unstructured, labels map[string]string) error {
			r, namespaced, rerr := resource(obj)
			if meta.IsNoMatchError(rerr) || namespaced {
				return nil
			}
			if rerr != nil {
				return rerr
			}
			live, rerr := r.Get(ctx, obj.GetName(), metav1.GetOptions{})
			if apierrors.IsNotFound(rerr) {
				return nil
			}
			if rerr != nil {
				return rerr
			}
			if !carries(live.GetLabels(), labels) {
				return nil
			}
			uid := live.GetUID()
			rerr = r.Delete(ctx, obj.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
			if apierrors.IsNotFound(rerr) {
				return nil
			}
			return rerr
		},
	}, nil
}

func carries(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

// namespaceGone waits until the namespace name no longer exists: it reads
// it, then watches it from that read, so a namespace still being deleted
// (its finalizers running) is waited out, and returns once it is deleted.
// A watch that ends or reports an error is opened again from a new read.
func (hc *hostClient) namespaceGone(ctx context.Context, name string) error {
	for {
		ns, err := hc.kube.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading namespace %s: %w", name, err)
		}
		w, err := hc.kube.CoreV1().Namespaces().Watch(ctx, metav1.ListOptions{
			FieldSelector:   fields.OneTermEqualSelector("metadata.name", name).String(),
			ResourceVersion: ns.ResourceVersion,
		})
		if err != nil {
			return fmt.Errorf("watching namespace %s: %w", name, err)
		}
		gone, err := deleted(ctx, w)
		w.Stop()
		if gone || err != nil {
			return err
		}
	}
}

// deleted reads w until a Deleted event (true), until it ends or reports
// an error (false: read again), or until ctx is done.
func deleted(ctx context.Context, w watch.Interface) (bool, error) {
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case ev, ok := <-w.ResultChan():
			if !ok || ev.Type == watch.Error {
				return false, nil
			}
			if ev.Type == watch.Deleted {
				return true, nil
			}
		}
	}
}
