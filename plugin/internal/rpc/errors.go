// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package rpc is the gRPC implementation of the plugin protocol: the
// servers a plugin (or, over the broker, its caller) serves, and the clients
// that make them look like cluster-providers' Go interfaces again.
package rpc

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/blairham/stack-spec/engine"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/blairham/cluster-providers/addon"
	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/plugin/pluginv1"
)

// The kinds of typed error an Error detail names.
const (
	kindNotFound        = "not-found"
	kindNotOwned        = "not-owned"
	kindUnsupported     = "unsupported"
	kindInsecure        = "insecure"
	kindNoOwner         = "no-owner"
	kindOptions         = "options"
	kindCapabilities    = "capabilities"
	kindUnknownProvider = "unknown-provider"
	kindUnknownAddon    = "unknown-addon"
	kindNotKubernetes   = "not-kubernetes"
)

// typedError is one typed error the protocol carries: how to find it in an
// error chain, and a new zero value to decode one into.
type typedError struct {
	find func(error) (any, bool)
	zero func() error
	kind string
	code codes.Code
}

func as[T error](err error) (any, bool) {
	var t T
	if errors.As(err, &t) {
		return t, true
	}
	return nil, false
}

func typedErrors() []typedError {
	return []typedError{
		{
			kind: kindNotFound,
			code: codes.NotFound,
			find: as[*cluster.NotFoundError],
			zero: func() error { return &cluster.NotFoundError{} },
		},
		{
			kind: kindNotOwned,
			code: codes.PermissionDenied,
			find: as[*cluster.NotOwnedError],
			zero: func() error { return &cluster.NotOwnedError{} },
		},
		{
			kind: kindUnsupported,
			code: codes.Unimplemented,
			find: as[*cluster.UnsupportedError],
			zero: func() error { return &cluster.UnsupportedError{} },
		},
		{
			kind: kindInsecure,
			code: codes.FailedPrecondition,
			find: as[*cluster.InsecureError],
			zero: func() error { return &cluster.InsecureError{} },
		},
		{
			kind: kindOptions,
			code: codes.InvalidArgument,
			find: as[*cluster.OptionsError],
			zero: func() error { return &cluster.OptionsError{} },
		},
		{
			kind: kindCapabilities,
			code: codes.FailedPrecondition,
			find: as[*cluster.CapabilitiesError],
			zero: func() error { return &cluster.CapabilitiesError{} },
		},
		{
			kind: kindUnknownProvider,
			code: codes.NotFound,
			find: as[*cluster.UnknownProviderError],
			zero: func() error { return &cluster.UnknownProviderError{} },
		},
		{
			kind: kindUnknownAddon,
			code: codes.NotFound,
			find: as[*addon.UnknownError],
			zero: func() error { return &addon.UnknownError{} },
		},
	}
}

// toStatus is err as a gRPC status, carrying its typed error when it has
// one, so the caller can rebuild it.
func toStatus(err error) error {
	if err == nil {
		return nil
	}
	code := codes.Unknown
	switch {
	case errors.Is(err, context.Canceled):
		code = codes.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		code = codes.DeadlineExceeded
	default:
	}
	var detail *pluginv1.Error
	for _, te := range typedErrors() {
		if v, ok := te.find(err); ok {
			b, jerr := json.Marshal(v)
			if jerr == nil {
				detail, code = &pluginv1.Error{Kind: te.kind, Json: b}, te.code
			}
			break
		}
	}
	switch {
	case detail != nil:
	case errors.Is(err, cluster.ErrNoOwner):
		detail, code = &pluginv1.Error{Kind: kindNoOwner}, codes.InvalidArgument
	case errors.Is(err, engine.ErrNotKubernetes):
		detail, code = &pluginv1.Error{Kind: kindNotKubernetes}, codes.FailedPrecondition
	default:
	}
	st := status.New(code, err.Error())
	if detail != nil {
		if withDetail, derr := st.WithDetails(detail); derr == nil {
			st = withDetail
		}
	}
	return st.Err()
}

// remoteError is an error from the other side of the wire: its message as
// the other side wrote it, wrapping the typed error it carried, if any.
type remoteError struct {
	typed error
	msg   string
}

func (e *remoteError) Error() string { return e.msg }
func (e *remoteError) Unwrap() error { return e.typed }

// fromStatus rebuilds the error a call failed with. A canceled or timed-out
// call wraps the context's error.
func fromStatus(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	re := &remoteError{msg: st.Message()}
	switch st.Code() {
	case codes.Canceled:
		re.typed = context.Canceled
	case codes.DeadlineExceeded:
		re.typed = context.DeadlineExceeded
	default:
	}
	for _, d := range st.Details() {
		e, ok := d.(*pluginv1.Error)
		if !ok {
			continue
		}
		switch e.GetKind() {
		case kindNoOwner:
			re.typed = cluster.ErrNoOwner
		case kindNotKubernetes:
			re.typed = engine.ErrNotKubernetes
		default:
		}
		for _, te := range typedErrors() {
			if te.kind != e.GetKind() {
				continue
			}
			v := te.zero()
			if json.Unmarshal(e.GetJson(), v) == nil {
				re.typed = v
			}
		}
	}
	return re
}
