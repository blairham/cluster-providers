// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kubeconfig keeps a tool's kubeconfig files and, only when asked,
// merges one into a kubeconfig file the caller names.
//
// A [Store] holds one self-contained file per environment in a private
// directory, by default under the XDG state directory ([DefaultDir]). Its
// files are the tool's own; nothing outside the store changes when one is
// written.
//
// [Export] and [Unexport] change a shared kubeconfig file, such as the one
// kubectl reads, and only the one path they are given: the package never
// finds a kubeconfig on its own, through KUBECONFIG or the home directory.
// They take a cross-process lock beside the file, write it atomically, keep
// everything they did not add, and never change its current context unless
// asked to.
package kubeconfig
