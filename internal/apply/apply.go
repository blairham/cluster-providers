// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package apply puts objects on a cluster and takes them away again, for
// add-ons: every object is server-side applied with the owner's labels, and
// removed only while its live copy still carries them.
package apply

import (
	"context"
	"fmt"
	"slices"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/restmapper"

	"github.com/blairham/cluster-providers/cluster"
)

// FieldManager names this module's server-side applies.
const FieldManager = "cluster-providers"

// Client applies and removes objects on one cluster.
type Client struct {
	Kube   kubernetes.Interface
	Dyn    dynamic.Interface
	Mapper meta.RESTMapper
}

// For returns a client for the session's cluster.
func For(ctx context.Context, s cluster.Session) (*Client, error) {
	cfg, err := cluster.RESTConfig(ctx, s)
	if err != nil {
		return nil, err
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	dc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &Client{
		Kube:   kube,
		Dyn:    dyn,
		Mapper: restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(dc)),
	}, nil
}

// Labels are the labels every object of one owner's add-on carries.
func Labels(owner, addon string) map[string]string {
	return map[string]string{cluster.OwnerLabel(): owner, "app.kubernetes.io/part-of": addon}
}

// Objects converts typed objects to unstructured ones.
func Objects(objs ...runtime.Object) ([]*unstructured.Unstructured, error) {
	out := make([]*unstructured.Unstructured, 0, len(objs))
	for _, o := range objs {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(o)
		if err != nil {
			return nil, err
		}
		u := &unstructured.Unstructured{Object: m}
		unstructured.RemoveNestedField(u.Object, "metadata", "creationTimestamp")
		unstructured.RemoveNestedField(u.Object, "status")
		out = append(out, u)
	}
	return out, nil
}

func (c *Client) resource(obj *unstructured.Unstructured) (dynamic.ResourceInterface, error) {
	gvk := obj.GroupVersionKind()
	m, err := c.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if err != nil {
		return nil, err
	}
	if m.Scope.Name() == meta.RESTScopeNameNamespace {
		return c.Dyn.Resource(m.Resource).Namespace(obj.GetNamespace()), nil
	}
	return c.Dyn.Resource(m.Resource), nil
}

// Apply labels each object and server-side applies it, in order.
func (c *Client) Apply(ctx context.Context, objs []*unstructured.Unstructured, labels map[string]string) error {
	for _, o := range objs {
		l := o.GetLabels()
		if l == nil {
			l = map[string]string{}
		}
		for k, v := range labels {
			l[k] = v
		}
		o.SetLabels(l)
		r, err := c.resource(o)
		if err != nil {
			return fmt.Errorf("%s %s: %w", o.GetKind(), o.GetName(), err)
		}
		if _, err = r.Apply(ctx, o.GetName(), o, metav1.ApplyOptions{FieldManager: FieldManager, Force: true}); err != nil {
			return fmt.Errorf("applying %s %s: %w", o.GetKind(), o.GetName(), err)
		}
	}
	return nil
}

// Remove deletes the objects in reverse order, each only while its live copy
// carries every one of labels. Missing objects, and kinds the cluster does
// not serve, are skipped.
func (c *Client) Remove(ctx context.Context, objs []*unstructured.Unstructured, labels map[string]string) error {
	for _, o := range slices.Backward(objs) {
		r, err := c.resource(o)
		if meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%s %s: %w", o.GetKind(), o.GetName(), err)
		}
		live, err := r.Get(ctx, o.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading %s %s: %w", o.GetKind(), o.GetName(), err)
		}
		if !Carries(live.GetLabels(), labels) {
			continue
		}
		uid := live.GetUID()
		err = r.Delete(ctx, o.GetName(), metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("deleting %s %s: %w", o.GetKind(), o.GetName(), err)
		}
	}
	return nil
}

// Carries reports whether have holds every label in want.
func Carries(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

// Ready reports whether a Deployment has every replica up to date and
// available.
func Ready(d *appsv1.Deployment) bool {
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	return d.Status.ObservedGeneration >= d.Generation && d.Status.UpdatedReplicas >= want &&
		d.Status.AvailableReplicas >= want
}

// Poll calls done every interval until it reports true, returns an error, or
// ctx ends.
func Poll(ctx context.Context, interval time.Duration, done func(context.Context) (bool, error)) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		ok, err := done(ctx)
		if err != nil || ok {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// Namespace returns the Namespace object for an add-on to apply and later
// remove, or nil when the namespace exists without labels: then the add-on
// uses it, and never labels or deletes it.
func Namespace(
	ctx context.Context,
	kube kubernetes.Interface,
	name string,
	labels map[string]string,
) ([]*unstructured.Unstructured, error) {
	ns, err := kube.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return nil, err
	case !Carries(ns.Labels, labels):
		return nil, nil
	}
	return Objects(&corev1.Namespace{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
	})
}

// Settled waits while the namespace is being deleted, so an Install right
// after an Uninstall does not race the namespace's removal. A missing or
// live namespace returns at once.
func Settled(ctx context.Context, kube kubernetes.Interface, name string, interval time.Duration) error {
	return Poll(ctx, interval, func(ctx context.Context) (bool, error) {
		ns, err := kube.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		return ns.DeletionTimestamp == nil, nil
	})
}
