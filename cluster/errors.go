// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package cluster

import (
	"fmt"
	"strings"
)

// Error is a constant error, so sentinels are immutable values.
type Error string

func (e Error) Error() string { return string(e) }

// The sentinels. Each typed error below matches one with errors.Is.
const (
	ErrNotFound    Error = "cluster not found"
	ErrNotOwned    Error = "cluster not owned by this caller"
	ErrUnsupported Error = "not supported by this provider"
	ErrNoOwner     Error = "no owner given"
	ErrInsecure    Error = "TLS verification would be skipped"
)

// NotFoundError means the cluster does not exist.
type NotFoundError struct {
	Provider string
	Ref      Ref
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("%s: cluster %q not found", e.Provider, e.Ref.Name)
}

// Is matches [ErrNotFound].
func (e *NotFoundError) Is(target error) bool { return target == ErrNotFound }

// NotOwnedError means the cluster exists without this caller's owner mark,
// so it is not deleted or adopted.
type NotOwnedError struct {
	Provider string
	Ref      Ref
	// Owner is the mark the cluster carries; empty when it carries none.
	Owner string
}

func (e *NotOwnedError) Error() string {
	if e.Owner == "" {
		return fmt.Sprintf("%s: cluster %q was not created by this caller", e.Provider, e.Ref.Name)
	}
	return fmt.Sprintf("%s: cluster %q belongs to %q", e.Provider, e.Ref.Name, e.Owner)
}

// Is matches [ErrNotOwned].
func (e *NotOwnedError) Is(target error) bool { return target == ErrNotOwned }

// UnsupportedError means the provider cannot do Op, such as create a
// cluster or grant a role.
type UnsupportedError struct {
	Provider, Op string
}

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("%s: %s is not supported", e.Provider, e.Op)
}

// Is matches [ErrUnsupported].
func (e *UnsupportedError) Is(target error) bool { return target == ErrUnsupported }

// InsecureError means a kubeconfig asked to skip TLS verification, which is
// never done.
type InsecureError struct {
	Provider string
}

func (e *InsecureError) Error() string {
	return fmt.Sprintf("%s: the kubeconfig skips TLS verification; refusing it", e.Provider)
}

// Is matches [ErrInsecure].
func (e *InsecureError) Is(target error) bool { return target == ErrInsecure }

// UnknownProviderError means no driver is registered under Name.
type UnknownProviderError struct {
	Name  string
	Known []string
}

func (e *UnknownProviderError) Error() string {
	if len(e.Known) == 0 {
		return fmt.Sprintf("unknown cluster provider %q (none is registered)", e.Name)
	}
	return fmt.Sprintf("unknown cluster provider %q (registered: %s)", e.Name, strings.Join(e.Known, ", "))
}

// OptionsError means a provider's options are bad. Problems lists every one.
type OptionsError struct {
	Provider string
	Problems []string
}

func (e *OptionsError) Error() string {
	return fmt.Sprintf("%s: bad options: %s", e.Provider, strings.Join(e.Problems, "; "))
}

// CapabilitiesError means a provider reported inconsistent capabilities.
// Problems lists every one.
type CapabilitiesError struct {
	Problems []string
}

func (e *CapabilitiesError) Error() string {
	return "inconsistent capabilities: " + strings.Join(e.Problems, "; ")
}

// DuplicateError means a name is already registered.
type DuplicateError struct {
	Name string
}

func (e *DuplicateError) Error() string {
	return fmt.Sprintf("cluster provider %q is already registered", e.Name)
}
