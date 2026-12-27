// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package plugin_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/blairham/cluster-providers/plugin"
)

type inner struct {
	Name string `yaml:"name"`
	Port int    `yaml:"port"`
}

type embedded struct {
	Region string `yaml:"region"`
}

type sample struct {
	Labels   map[string]string `yaml:"labels"`
	Values   map[string]any    `yaml:"values"`
	Nested   *inner            `yaml:"nested"`
	embedded `yaml:",inline"`
	Skipped  string        `yaml:"-"`
	Plain    string        // key "plain"
	Groups   []inner       `yaml:"groups"`
	Timeout  time.Duration `yaml:"timeout"`
	Ratio    float64       `yaml:"ratio"`
	On       bool          `yaml:"on"`
}

func node(t *testing.T, src string) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(src), &n); err != nil {
		t.Fatal(err)
	}
	return &n
}

func TestSchemaFollowsTheYAMLKeys(t *testing.T) {
	s := plugin.SchemaOf(&sample{})
	keys := make([]string, 0, len(s.Properties))
	for k := range s.Properties {
		keys = append(keys, k)
	}
	for _, want := range []string{"labels", "values", "nested", "region", "plain", "groups", "timeout", "ratio", "on"} {
		if s.Properties[want] == nil {
			t.Errorf("no property %q in %v", want, keys)
		}
	}
	if s.Properties["skipped"] != nil || s.Properties["-"] != nil || s.Properties["embedded"] != nil {
		t.Errorf("properties %v include a skipped or inlined field", keys)
	}
	if plugin.SchemaOf(nil) != nil {
		t.Error("no options have a schema")
	}
}

func TestSchemaCheckFindsEveryProblem(t *testing.T) {
	s := plugin.SchemaOf(&sample{})
	good := `
labels: {a: b}
values: {anything: [1, {deep: true}]}
nested: {name: web, port: 80}
region: east
plain: x
groups: [{name: a}, {name: b, port: 2}]
timeout: 10m
ratio: 1
on: true
`
	if p := s.Check(node(t, good)); len(p) > 0 {
		t.Errorf("good options refused: %v", p)
	}
	if p := s.Check(node(t, "nested: ~\ngroups: null")); len(p) > 0 {
		t.Errorf("nulls refused: %v", p)
	}
	bad := `
color: blue
nested: {name: web, extra: 1}
groups: [{name: a}, {nme: b}]
ratio: high
on: maybe
timeout: [1]
labels: x
`
	p := s.Check(node(t, bad))
	for _, want := range []string{
		`unknown field "color"`,
		`unknown field "extra" at nested`,
		`unknown field "nme" at groups[1]`,
		`ratio is "high"`,
		`on is "maybe"`,
		`timeout is a sequence`,
		`labels is "x"`,
	} {
		if !strings.Contains(strings.Join(p, "\n"), want) {
			t.Errorf("problems %q lack %q", p, want)
		}
	}
	if len(p) != 7 {
		t.Errorf("%d problems, want 7: %q", len(p), p)
	}
}

func TestSchemaRoundTripsAsJSONSchema(t *testing.T) {
	s := plugin.SchemaOf(&sample{})
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"additionalProperties":false`) {
		t.Errorf("a struct's schema is not closed: %s", b)
	}
	var back plugin.Schema
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&back, s) {
		t.Errorf("round trip changed the schema:\n%s", b)
	}
}

func TestRawOptionsMergeLayers(t *testing.T) {
	o := plugin.NewRawOptions(plugin.SchemaOf(&sample{}))
	for _, layer := range []string{
		"region: east\nnested: {name: web, port: 80}\ngroups: [{name: a}]",
		"nested: {port: 81}\ngroups: [{name: b}]",
		"", // an empty layer changes nothing
	} {
		if err := o.Set([]byte(layer)); err != nil {
			t.Fatal(err)
		}
	}
	b, err := o.YAML()
	if err != nil {
		t.Fatal(err)
	}
	var got sample
	if err := yaml.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if got.Region != "east" || got.Nested == nil || *got.Nested != (inner{Name: "web", Port: 81}) ||
		len(got.Groups) != 1 || got.Groups[0].Name != "b" {
		t.Errorf("merged %+v from\n%s", got, b)
	}
	if err := o.Set([]byte("color: blue")); err == nil || !strings.Contains(err.Error(), "color") {
		t.Errorf("an unknown key: %v", err)
	}
	if b, err := plugin.NewRawOptions(nil).YAML(); err != nil || b != nil {
		t.Errorf("empty options are %q %v, want none", b, err)
	}
}

func TestFamiliesAreDistinct(t *testing.T) {
	p, a := plugin.ProviderFamily(), plugin.AddonFamily()
	for _, f := range []struct {
		name string
		typ  string
		got  string
	}{{"provider", "cluster/provider", p.Type}, {"addon", "cluster/addon", a.Type}} {
		if f.got != f.typ {
			t.Errorf("%s family type %q, want %q", f.name, f.got, f.typ)
		}
	}
	if p.Cookie == a.Cookie || p.Name == a.Name {
		t.Error("the families share a cookie or a name")
	}
	if err := p.Validate(); err != nil {
		t.Error(err)
	}
	if err := a.Validate(); err != nil {
		t.Error(err)
	}
}
