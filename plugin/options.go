// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"errors"
	"strings"

	"go.yaml.in/yaml/v3"
)

// RawOptions are a plugin driver's options as the caller holds them: YAML,
// checked against the schema the plugin reports, since the caller has no Go
// type for them. A dialed driver's Options returns one, so stack-spec's
// backends package decodes a backend's options into it like any other.
//
// Each YAML layer it is decoded from is merged over the ones before, a
// mapping key at a time, the way stack-spec layers a backend over its
// defaults. The plugin decodes the result strictly into its own type.
type RawOptions struct {
	node   *yaml.Node
	schema *Schema
}

// NewRawOptions returns empty options checked against s. A nil s allows
// anything.
func NewRawOptions(s *Schema) *RawOptions { return &RawOptions{schema: s} }

// Schema is the schema the options are checked against.
func (o *RawOptions) Schema() *Schema { return o.schema }

// UnmarshalYAML checks n against the schema and merges it over what the
// options already hold. Every problem is reported in one error.
func (o *RawOptions) UnmarshalYAML(n *yaml.Node) error {
	for n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		n = n.Content[0]
	}
	if problems := o.schema.Check(n); len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil
	}
	o.node = merge(o.node, n)
	return nil
}

// MarshalYAML returns the options as they are held.
func (o *RawOptions) MarshalYAML() (any, error) {
	if o.node == nil {
		return map[string]any{}, nil
	}
	return o.node, nil
}

// Set decodes YAML into the options, as UnmarshalYAML, from bytes.
func (o *RawOptions) Set(b []byte) error {
	var n yaml.Node
	if err := yaml.Unmarshal(b, &n); err != nil {
		return err
	}
	if n.Kind == 0 {
		return nil // empty document
	}
	return o.UnmarshalYAML(&n)
}

// YAML returns the options as YAML; empty when nothing was set.
func (o *RawOptions) YAML() ([]byte, error) {
	if o == nil || o.node == nil {
		return nil, nil
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	if err := enc.Encode(o.node); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// merge returns over merged onto base: mappings key by key, recursively;
// anything else replaces what was there.
func merge(base, over *yaml.Node) *yaml.Node {
	if base == nil || base.Kind != yaml.MappingNode || over.Kind != yaml.MappingNode {
		return clone(over)
	}
	out := clone(base)
	for i := 0; i+1 < len(over.Content); i += 2 {
		k, v := over.Content[i], over.Content[i+1]
		found := false
		for j := 0; j+1 < len(out.Content); j += 2 {
			if out.Content[j].Value == k.Value {
				out.Content[j+1] = merge(out.Content[j+1], v)
				found = true
				break
			}
		}
		if !found {
			out.Content = append(out.Content, clone(k), clone(v))
		}
	}
	return out
}

func clone(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, x := range n.Content {
		c.Content[i] = clone(x)
	}
	return &c
}
