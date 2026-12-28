// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package docker_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blairham/cluster-providers/cluster"
	"github.com/blairham/cluster-providers/docker"
	"github.com/blairham/cluster-providers/internal/dockertest"
)

// isolateConfig is isolate plus a process DOCKER_CONFIG and DOCKER_CONTEXT
// that would fail if read, and returns an empty Docker config directory for
// a test's Settings.Env.
func isolateConfig(t *testing.T) string {
	t.Helper()
	dir := isolate(t)
	t.Setenv("DOCKER_CONFIG", filepath.Join(dir, "process-docker-config"))
	t.Setenv("DOCKER_CONTEXT", "process-context")
	config := filepath.Join(dir, "docker-config")
	if err := os.MkdirAll(config, 0o700); err != nil {
		t.Fatal(err)
	}
	return config
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func contextID(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])
}

// writeContext adds a context to the store under config, the way the docker
// CLI lays it out, with d's TLS material when d has any.
func writeContext(t *testing.T, config, name, host string, skipVerify bool, d *dockertest.Daemon) {
	t.Helper()
	writeFile(t, filepath.Join(config, "contexts", "meta", contextID(name), "meta.json"), fmt.Sprintf(
		`{"Name":%q,"Metadata":{"Description":"test"},"Endpoints":{"docker":{"Host":%q,"SkipTLSVerify":%t}}}`,
		name, host, skipVerify,
	))
	if d != nil && d.Endpoint.TLS != nil {
		dir := filepath.Join(config, "contexts", "tls", contextID(name), "docker")
		writeFile(t, filepath.Join(dir, "ca.pem"), string(d.Endpoint.TLS.CA))
		writeFile(t, filepath.Join(dir, "cert.pem"), string(d.Endpoint.TLS.Cert))
		writeFile(t, filepath.Join(dir, "key.pem"), string(d.Endpoint.TLS.Key))
	}
}

func setCurrent(t *testing.T, config, name string) {
	t.Helper()
	writeFile(t, filepath.Join(config, "config.json"), fmt.Sprintf(`{"auths":{},"currentContext":%q}`, name))
}

// reaches opens the provider env chooses and checks that it reaches d.
func reaches(t *testing.T, env []string, d *dockertest.Daemon) {
	t.Helper()
	p, err := docker.Driver().Open(t.Context(), &docker.Options{}, cluster.Settings{Owner: "test", Env: env})
	if err != nil {
		t.Fatalf("Open with %q: %v", env, err)
	}
	before := d.Requests.Load()
	info, err := p.Lookup(t.Context(), cluster.Ref{})
	if err != nil || info.ID != d.ID {
		t.Fatalf("Lookup with %q = %+v, %v; want daemon %s", env, info, err, d.ID)
	}
	if d.Requests.Load() == before {
		t.Errorf("with %q the daemon was never asked", env)
	}
}

// localSocket checks that env chooses docker.DefaultHost(): the provider
// opens, and its reads name the local socket.
func localSocket(t *testing.T, env []string) {
	t.Helper()
	p, err := docker.Driver().Open(t.Context(), &docker.Options{}, cluster.Settings{Owner: "test", Env: env})
	if err != nil {
		t.Fatalf("Open with %q: %v", env, err)
	}
	// A machine with a daemon at the local socket answers; any other error
	// must name the socket.
	if _, err = p.Lookup(t.Context(), cluster.Ref{}); err != nil &&
		!strings.Contains(err.Error(), "the daemon at "+docker.DefaultHost()) {
		t.Errorf("with %q Lookup = %v, want the local socket", env, err)
	}
}

func TestTheContextPrecedence(t *testing.T) {
	config := isolateConfig(t)
	fromHost, fromEnv, fromConfig := dockertest.Unix(t), dockertest.Unix(t), dockertest.Unix(t)
	writeContext(t, config, "named", fromEnv.Endpoint.Host, false, nil)
	writeContext(t, config, "current", fromConfig.Endpoint.Host, false, nil)
	setCurrent(t, config, "current")
	base := []string{"DOCKER_CONFIG=" + config}

	// 1. DOCKER_HOST wins over both contexts.
	reaches(t, append(base, "DOCKER_HOST="+fromHost.Endpoint.Host, "DOCKER_CONTEXT=named"), fromHost)
	// 2. Then DOCKER_CONTEXT, over the config's currentContext.
	reaches(t, append(base, "DOCKER_CONTEXT=named"), fromEnv)
	// 3. Then currentContext.
	reaches(t, base, fromConfig)
	// 3, found through HOME when DOCKER_CONFIG is unset.
	home := t.TempDir()
	writeContext(t, filepath.Join(home, ".docker"), "current", fromConfig.Endpoint.Host, false, nil)
	setCurrent(t, filepath.Join(home, ".docker"), "current")
	reaches(t, []string{"HOME=" + home}, fromConfig)
	// The options win over all of them.
	p, err := docker.Driver().Open(t.Context(), &docker.Options{Host: fromHost.Endpoint.Host},
		cluster.Settings{Owner: "test", Env: append(base, "DOCKER_CONTEXT=named")})
	if err != nil {
		t.Fatal(err)
	}
	if info, err := p.Lookup(t.Context(), cluster.Ref{}); err != nil || info.ID != fromHost.ID {
		t.Errorf("Lookup with Host set over a context = %+v, %v", info, err)
	}
}

func TestTheDefaultContextIsTheLocalSocket(t *testing.T) {
	config := isolateConfig(t)
	// 4. No config at all, no config file, and no current context.
	localSocket(t, nil)
	localSocket(t, []string{"DOCKER_CONFIG=" + config})
	writeFile(t, filepath.Join(config, "config.json"), `{"auths":{}}`)
	localSocket(t, []string{"DOCKER_CONFIG=" + config})
	// "default", by name or as the current context, with no store entry.
	localSocket(t, []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=default"})
	setCurrent(t, config, "default")
	localSocket(t, []string{"DOCKER_CONFIG=" + config})
	// "default" through DOCKER_CONTEXT overrides a named current context.
	setCurrent(t, config, "missing")
	localSocket(t, []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=default"})
}

func TestAContextCarriesItsTLSMaterial(t *testing.T) {
	config := isolateConfig(t)
	d := dockertest.TLS(t)
	writeContext(t, config, "secure", d.Endpoint.Host, false, d)
	env := []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=secure"}
	reaches(t, env, d)
	p, err := docker.Driver().Open(t.Context(), &docker.Options{}, cluster.Settings{Owner: "test", Env: env})
	if err != nil {
		t.Fatal(err)
	}
	s, err := p.Open(t.Context(), cluster.Ref{})
	if err != nil {
		t.Fatal(err)
	}
	ep, err := dockerEndpoint(t, s)
	if err != nil || ep.Host != d.Endpoint.Host || ep.TLS == nil ||
		string(ep.TLS.CA) != string(d.Endpoint.TLS.CA) || string(ep.TLS.Key) != string(d.Endpoint.TLS.Key) {
		t.Errorf("endpoint %+v, %v: want the context's host and TLS material", ep, err)
	}
	// Without its material the same context is refused: a tcp endpoint on
	// another machine needs TLS, and this one cannot be verified.
	writeContext(t, config, "bare", "tcp://203.0.113.7:2376", false, nil)
	_, err = docker.Driver().Open(t.Context(), &docker.Options{},
		cluster.Settings{Owner: "test", Env: []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=bare"}})
	if err == nil || !strings.Contains(err.Error(), "needs tls") {
		t.Errorf("a tcp context with no TLS material = %v, want refused", err)
	}
}

func TestContextsAreChecked(t *testing.T) {
	config := isolateConfig(t)
	writeContext(t, config, "insecure", "tcp://203.0.113.7:2376", true, nil)
	writeContext(t, config, "remote", "ssh://user@example.dev", false, nil)
	writeFile(t, filepath.Join(config, "contexts", "meta", contextID("broken"), "meta.json"), `{"Endpoints":`)
	writeFile(t, filepath.Join(config, "contexts", "meta", contextID("empty"), "meta.json"), `{"Endpoints":{}}`)
	badConfig := filepath.Join(t.TempDir(), "bad")
	writeFile(t, filepath.Join(badConfig, "config.json"), `{"currentContext":`)
	missingCurrent := filepath.Join(t.TempDir(), "missing")
	setCurrent(t, missingCurrent, "gone")
	cases := map[string]struct {
		env  []string
		want []string
	}{
		"missing named context": {
			env:  []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=nowhere"},
			want: []string{`"nowhere"`, "DOCKER_CONTEXT", "does not exist", "docker context use", "DOCKER_HOST"},
		},
		"missing current context": {
			env:  []string{"DOCKER_CONFIG=" + missingCurrent},
			want: []string{`"gone"`, "currentContext in " + filepath.Join(missingCurrent, "config.json"), "does not exist"},
		},
		"malformed meta.json": {
			env:  []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=broken"},
			want: []string{`"broken"`, "meta.json", "unexpected end of JSON input"},
		},
		"no docker endpoint": {
			env:  []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=empty"},
			want: []string{`"empty"`, "no docker endpoint"},
		},
		"malformed config.json": {
			env:  []string{"DOCKER_CONFIG=" + badConfig},
			want: []string{filepath.Join(badConfig, "config.json"), "unexpected end of JSON input"},
		},
		"skips verification": {
			env:  []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=insecure"},
			want: []string{`"insecure"`, "skips TLS verification"},
		},
		"ssh context": {
			env:  []string{"DOCKER_CONFIG=" + config, "DOCKER_CONTEXT=remote"},
			want: []string{`"ssh"`},
		},
		"relative DOCKER_CONFIG": {
			env:  []string{"DOCKER_CONFIG=docker-config"},
			want: []string{"DOCKER_CONFIG", "not an absolute path"},
		},
		"no store to look in": {
			env:  []string{"DOCKER_CONTEXT=named"},
			want: []string{`"named"`, "neither DOCKER_CONFIG nor HOME"},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := docker.Driver().Open(t.Context(), &docker.Options{}, cluster.Settings{Owner: "test", Env: c.env})
			var oe *cluster.OptionsError
			if !errors.As(err, &oe) {
				t.Fatalf("Open = %v, want an options error", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("Open = %v, want it to name %q", err, w)
				}
			}
		})
	}
}

func TestDockersConfigIsOnlyRead(t *testing.T) {
	config := isolateConfig(t)
	d := dockertest.Unix(t)
	writeContext(t, config, "current", d.Endpoint.Host, false, nil)
	setCurrent(t, config, "current")
	before := snapshot(t, config)
	reaches(t, []string{"DOCKER_CONFIG=" + config}, d)
	if after := snapshot(t, config); after != before {
		t.Errorf("the docker config changed:\nbefore %s\nafter  %s", before, after)
	}
}

// snapshot lists every file under dir with its mode, size and content.
func snapshot(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %v %d %d;", path, info.Mode(), info.Size(), info.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}
