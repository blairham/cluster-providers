// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// DefaultContext is the name of Docker's built-in context, which means the
// local socket ([DefaultHost]).
func DefaultContext() string { return "default" }

// dockerContext is the endpoint a Docker context names.
type dockerContext struct {
	host string
	tls  TLS
}

// fromContext resolves the Docker context vars choose: DOCKER_CONTEXT, else
// currentContext in $DOCKER_CONFIG/config.json ($HOME/.docker when
// DOCKER_CONFIG is unset). It returns nil for the default context, and for
// no context at all, which both mean [DefaultHost]. It only reads.
func fromContext(vars map[string]string) (*dockerContext, []string) {
	dir := vars["DOCKER_CONFIG"]
	switch {
	case dir != "" && !filepath.IsAbs(dir):
		return nil, []string{fmt.Sprintf("DOCKER_CONFIG %q is not an absolute path", dir)}
	case dir == "" && vars["HOME"] != "":
		dir = filepath.Join(vars["HOME"], ".docker")
	}
	name, from := vars["DOCKER_CONTEXT"], "DOCKER_CONTEXT"
	if name == "" && dir != "" {
		config := filepath.Join(dir, "config.json")
		var c struct {
			CurrentContext string `json:"currentContext"`
		}
		ok, err := readJSON(config, &c)
		if err != nil {
			return nil, []string{fmt.Sprintf("docker config %s: %v", config, err)}
		}
		if ok {
			name, from = c.CurrentContext, "currentContext in "+config
		}
	}
	if name == "" || name == DefaultContext() {
		return nil, nil
	}
	if dir == "" {
		return nil, []string{fmt.Sprintf(
			"docker context %q (from %s): neither DOCKER_CONFIG nor HOME is set, so Docker's context store cannot be found; "+
				"set one of them, or DOCKER_HOST", name, from,
		)}
	}
	sum := sha256.Sum256([]byte(name))
	id := hex.EncodeToString(sum[:])
	meta := filepath.Join(dir, "contexts", "meta", id, "meta.json")
	var m struct {
		Endpoints map[string]struct {
			Host          string `json:"Host"`
			SkipTLSVerify bool   `json:"SkipTLSVerify"`
		} `json:"Endpoints"`
	}
	ok, err := readJSON(meta, &m)
	if err != nil {
		return nil, []string{fmt.Sprintf("docker context %q: %s: %v", name, meta, err)}
	}
	if !ok {
		return nil, []string{fmt.Sprintf(
			"docker context %q (from %s) does not exist in %s; "+
				`choose an existing one with "docker context use" or DOCKER_CONTEXT, or set DOCKER_HOST`,
			name, from, filepath.Join(dir, "contexts"),
		)}
	}
	ep, found := m.Endpoints["docker"]
	switch {
	case !found || ep.Host == "":
		return nil, []string{fmt.Sprintf("docker context %q: %s names no docker endpoint host", name, meta)}
	case ep.SkipTLSVerify:
		return nil, []string{
			fmt.Sprintf(
				"docker context %q skips TLS verification; this provider always verifies, so give the context its CA, or set DOCKER_HOST",
				name,
			),
		}
	}
	c := &dockerContext{host: ep.Host}
	tlsDir := filepath.Join(dir, "contexts", "tls", id, "docker")
	for file, field := range map[string]*string{"ca.pem": &c.tls.CA, "cert.pem": &c.tls.Cert, "key.pem": &c.tls.Key} {
		p := filepath.Join(tlsDir, file)
		if _, err := os.Stat(p); err == nil {
			*field = p
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, []string{fmt.Sprintf("docker context %q: %v", name, err)}
		}
	}
	return c, nil
}

// readJSON decodes the file at path into v, reporting false for a file that
// is not there.
func readJSON(path string, v any) (bool, error) {
	b, err := os.ReadFile(path) //nolint:gosec // Docker's own config, where the caller's environment puts it
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if uerr := json.Unmarshal(b, v); uerr != nil {
		return false, uerr
	}
	return true, nil
}
