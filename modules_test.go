// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package clusterproviders_test

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// workspaceModules returns go.work's use list, without "./", sorted.
func workspaceModules(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile("go.work")
	if err != nil {
		t.Fatal(err)
	}
	var mods []string
	in := false
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSpace(line)
		switch {
		case line == "use (":
			in = true
		case line == ")":
			in = false
		case in && line != "":
			mods = append(mods, strings.TrimPrefix(line, "./"))
		}
	}
	slices.Sort(mods)
	return mods
}

// Every module is a release-please package, and the root package excludes
// every other module's path: a fix inside a sub-module releases that module,
// not the main one too. A new sub-module that misses either list fails here.
func TestEveryModuleIsReleasedOnItsOwn(t *testing.T) {
	t.Parallel()
	mods := workspaceModules(t)
	if !slices.Contains(mods, ".") || len(mods) < 2 {
		t.Fatalf("go.work's modules %v: want the main module and its sub-modules", mods)
	}
	b, err := os.ReadFile("release-please-config.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Packages map[string]struct {
			ExcludePaths []string `json:"exclude-paths"`
		} `json:"packages"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	pkgs := make([]string, 0, len(cfg.Packages))
	for p := range cfg.Packages {
		pkgs = append(pkgs, p)
	}
	slices.Sort(pkgs)
	if !slices.Equal(pkgs, mods) {
		t.Errorf("release-please packages %v, want go.work's modules %v", pkgs, mods)
	}
	subs := slices.DeleteFunc(slices.Clone(mods), func(m string) bool { return m == "." })
	excluded := slices.Sorted(slices.Values(cfg.Packages["."].ExcludePaths))
	if !slices.Equal(excluded, subs) {
		t.Errorf("the root package excludes %v, want every sub-module %v", excluded, subs)
	}
}
