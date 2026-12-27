// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubeconfig

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// ExportOptions shape an [Export].
type ExportOptions struct {
	// Context names the context, cluster and user in the target file. Empty
	// keeps the exported context's own name.
	Context string
	// SetCurrent makes the exported context the file's current context.
	SetCurrent bool
}

// ConflictError means [Export] would overwrite a cluster or user entry that
// another context in the target file refers to.
type ConflictError struct {
	// Path is the target file.
	Path string
	// Kind is "cluster" or "user".
	Kind string
	// Name is the entry's name, which is also the exported context's.
	Name string
	// Context is the other context that refers to the entry.
	Context string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("kubeconfig: %s: the %s %q belongs to the context %q; refusing to overwrite it",
		e.Path, e.Kind, e.Name, e.Context)
}

// Export merges kubeconfig's current context (or its only one), with that
// context's cluster and user, into the kubeconfig file at path. In the file
// all three are named o.Context, or the context's own name when that is
// empty, and replace any entries of that name; a cluster or user another
// context still refers to is never replaced ([*ConflictError]). Every other
// entry and setting is kept, the current context changes only when
// o.SetCurrent is set, and comments are not kept. A missing file is created
// mode 0600. The file is written atomically under a lock beside it, and a
// symbolic link at path is followed.
func Export(path string, kubeconfig []byte, o ExportOptions) error {
	if path == "" {
		return errors.New("kubeconfig: no file to export to")
	}
	from, c, cl, u, err := pick(kubeconfig)
	if err != nil {
		return err
	}
	name := o.Context
	if name == "" {
		name = from
	}
	target := resolve(path)
	return withLock(lockPath(target), func() error {
		dst, err := load(target)
		if err != nil {
			return err
		}
		if cerr := conflict(dst, target, name); cerr != nil {
			return cerr
		}
		old := dst.Contexts[name]
		nc := c.DeepCopy()
		nc.Cluster, nc.AuthInfo = name, name
		dst.Clusters[name], dst.AuthInfos[name], dst.Contexts[name] = cl.DeepCopy(), u.DeepCopy(), nc
		if old != nil {
			prune(dst, old.Cluster, old.AuthInfo)
		}
		if o.SetCurrent {
			dst.CurrentContext = name
		}
		return save(target, dst)
	})
}

// pick returns the context to export from a kubeconfig, with its name, its
// cluster and its user: the current context, or the only one.
func pick(kubeconfig []byte) (
	string, *clientcmdapi.Context, *clientcmdapi.Cluster, *clientcmdapi.AuthInfo, error,
) {
	src, err := clientcmd.Load(kubeconfig)
	if err != nil {
		return "", nil, nil, nil, fmt.Errorf("kubeconfig: reading the kubeconfig to export: %w", err)
	}
	from := src.CurrentContext
	if from == "" && len(src.Contexts) == 1 {
		for name := range src.Contexts {
			from = name
		}
	}
	c, ok := src.Contexts[from]
	if !ok {
		return "", nil, nil, nil, fmt.Errorf("kubeconfig: the kubeconfig to export has no current context %q", from)
	}
	cl, u := src.Clusters[c.Cluster], src.AuthInfos[c.AuthInfo]
	if cl == nil || u == nil {
		return "", nil, nil, nil, fmt.Errorf("kubeconfig: the context %q names a missing cluster or user", from)
	}
	return from, c, cl, u, nil
}

// conflict reports a [*ConflictError] when a context other than name refers
// to the cluster or user name, which Export would replace.
func conflict(cfg *clientcmdapi.Config, path, name string) error {
	for other, c := range cfg.Contexts {
		switch {
		case other == name:
		case c.Cluster == name:
			return &ConflictError{Path: path, Kind: "cluster", Name: name, Context: other}
		case c.AuthInfo == name:
			return &ConflictError{Path: path, Kind: "user", Name: name, Context: other}
		}
	}
	return nil
}

// Unexport removes context from the kubeconfig file at path, with its
// cluster and user when no other context refers to them. When it was the
// current context, the file is left with none. A missing file or context is
// not an error. Like [Export], it writes atomically under the lock.
func Unexport(path, context string) error {
	if path == "" {
		return errors.New("kubeconfig: no file to unexport from")
	}
	target := resolve(path)
	if _, err := os.Stat(target); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return withLock(lockPath(target), func() error {
		dst, err := load(target)
		if err != nil {
			return err
		}
		c, ok := dst.Contexts[context]
		if !ok {
			return nil
		}
		delete(dst.Contexts, context)
		prune(dst, c.Cluster, c.AuthInfo)
		if dst.CurrentContext == context {
			dst.CurrentContext = ""
		}
		return save(target, dst)
	})
}

// prune deletes the cluster and user unless a context still refers to them.
func prune(cfg *clientcmdapi.Config, cluster, user string) {
	clusterUsed, userUsed := false, false
	for _, c := range cfg.Contexts {
		clusterUsed = clusterUsed || c.Cluster == cluster
		userUsed = userUsed || c.AuthInfo == user
	}
	if !clusterUsed {
		delete(cfg.Clusters, cluster)
	}
	if !userUsed {
		delete(cfg.AuthInfos, user)
	}
}

// resolve follows a symbolic link at path, so the rename that replaces the
// file replaces its target rather than the link.
func resolve(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	return path
}

// lockPath is the lock beside a kubeconfig file. It is not path+".lock",
// which kubectl creates and removes as its own lock.
func lockPath(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".lock")
}

func load(path string) (*clientcmdapi.Config, error) {
	b, err := os.ReadFile(path) //nolint:gosec // the caller names the file
	if errors.Is(err, fs.ErrNotExist) {
		return clientcmdapi.NewConfig(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("kubeconfig: %w", err)
	}
	cfg, err := clientcmd.Load(b)
	if err != nil {
		return nil, fmt.Errorf("kubeconfig: reading %s: %w", path, err)
	}
	if cfg.Clusters == nil {
		cfg.Clusters = map[string]*clientcmdapi.Cluster{}
	}
	if cfg.AuthInfos == nil {
		cfg.AuthInfos = map[string]*clientcmdapi.AuthInfo{}
	}
	if cfg.Contexts == nil {
		cfg.Contexts = map[string]*clientcmdapi.Context{}
	}
	return cfg, nil
}

func save(path string, cfg *clientcmdapi.Config) error {
	b, err := clientcmd.Write(*cfg)
	if err != nil {
		return fmt.Errorf("kubeconfig: %w", err)
	}
	return writeFile(path, b)
}
