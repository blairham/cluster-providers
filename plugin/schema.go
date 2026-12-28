// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// The JSON Schema types a [Schema] uses.
const (
	TypeObject  = "object"
	TypeArray   = "array"
	TypeString  = "string"
	TypeInteger = "integer"
	TypeNumber  = "number"
	TypeBoolean = "boolean"
)

// Schema is the subset of JSON Schema a plugin reports for its options:
// types, an object's properties, whether it allows others, and an array's
// items. An empty Schema allows anything.
type Schema struct {
	// Properties are an object's known keys.
	Properties map[string]*Schema
	// Additional is the schema of an object's other keys; nil with Closed
	// false allows any, and Closed refuses them.
	Additional *Schema
	// Items is an array's element schema.
	Items *Schema
	// Types are the JSON types allowed; empty allows any.
	Types []string
	// Closed refuses an object key that Properties does not name.
	Closed bool
}

// schemaJSON is a Schema as JSON Schema.
type schemaJSON struct {
	Properties           map[string]*Schema `json:"properties,omitempty"`
	Items                *Schema            `json:"items,omitempty"`
	AdditionalProperties json.RawMessage    `json:"additionalProperties,omitempty"`
	Type                 []string           `json:"type,omitempty"`
}

// MarshalJSON writes s as JSON Schema.
func (s *Schema) MarshalJSON() ([]byte, error) {
	j := schemaJSON{Properties: s.Properties, Items: s.Items, Type: s.Types}
	switch {
	case s.Closed:
		j.AdditionalProperties = json.RawMessage("false")
	case s.Additional != nil:
		b, err := json.Marshal(s.Additional)
		if err != nil {
			return nil, err
		}
		j.AdditionalProperties = b
	}
	return json.Marshal(j)
}

// UnmarshalJSON reads the JSON Schema MarshalJSON writes.
func (s *Schema) UnmarshalJSON(b []byte) error {
	var j schemaJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	*s = Schema{Properties: j.Properties, Items: j.Items, Types: j.Type}
	switch strings.TrimSpace(string(j.AdditionalProperties)) {
	case "", "true":
	case "false":
		s.Closed = true
	default:
		s.Additional = &Schema{}
		return json.Unmarshal(j.AdditionalProperties, s.Additional)
	}
	return nil
}

// SchemaOf returns the schema of v's type, as the YAML library decodes it:
// a struct's keys are its `yaml` tag names (else its lowercased field
// names), "-" is skipped and ",inline" lifts an embedded struct's keys. A
// type that decodes itself (a yaml.Unmarshaler) allows anything.
func SchemaOf(v any) *Schema {
	if v == nil {
		return nil
	}
	return schemaOf(reflect.TypeOf(v), map[reflect.Type]bool{})
}

func schemaOf(t reflect.Type, seen map[reflect.Type]bool) *Schema {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[yaml.Unmarshaler]()) || seen[t] {
		return &Schema{}
	}
	if t == reflect.TypeFor[time.Duration]() {
		return &Schema{Types: []string{TypeString, TypeInteger}}
	}
	switch t.Kind() {
	case reflect.Struct:
		seen[t] = true
		defer delete(seen, t)
		s := &Schema{Types: []string{TypeObject}, Properties: map[string]*Schema{}, Closed: true}
		addFields(s, t, seen)
		return s
	case reflect.Map:
		return &Schema{Types: []string{TypeObject}, Additional: schemaOf(t.Elem(), seen)}
	case reflect.Slice, reflect.Array:
		return &Schema{Types: []string{TypeArray}, Items: schemaOf(t.Elem(), seen)}
	case reflect.String:
		return &Schema{Types: []string{TypeString}}
	case reflect.Bool:
		return &Schema{Types: []string{TypeBoolean}}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return &Schema{Types: []string{TypeInteger}}
	case reflect.Float32, reflect.Float64:
		return &Schema{Types: []string{TypeNumber}}
	default:
		return &Schema{}
	}
}

func addFields(s *Schema, t reflect.Type, seen map[reflect.Type]bool) {
	for f := range t.Fields() {
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		tag := f.Tag.Get("yaml")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		if strings.Contains(opts, "inline") {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				addFields(s, ft, seen)
			}
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		s.Properties[name] = schemaOf(f.Type, seen)
	}
}

// Check reports every way n breaks s, each naming the path of the value it
// is about, such as `unknown field "size" at nodes[0]`. A null value
// passes anywhere: it decodes to the zero value.
func (s *Schema) Check(n *yaml.Node) []string {
	var problems []string
	s.check(n, "", &problems)
	return problems
}

func (s *Schema) check(n *yaml.Node, path string, problems *[]string) {
	if s == nil || n == nil {
		return
	}
	for n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
		n = n.Content[0]
	}
	if n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return
	}
	if len(s.Types) > 0 && !slices.ContainsFunc(s.Types, func(t string) bool { return matches(t, n) }) {
		*problems = append(*problems, fmt.Sprintf("%s is %s, want %s", where(path), kindOf(n), strings.Join(s.Types, " or ")))
		return
	}
	switch n.Kind {
	case yaml.MappingNode:
		s.checkMapping(n, path, problems)
	case yaml.SequenceNode:
		for i, v := range n.Content {
			s.Items.check(v, path+"["+strconv.Itoa(i)+"]", problems)
		}
	default:
	}
}

// checkMapping checks a mapping's keys and their values.
func (s *Schema) checkMapping(n *yaml.Node, path string, problems *[]string) {
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i].Value, n.Content[i+1]
		p := join(path, k)
		switch ps, ok := s.Properties[k]; {
		case ok:
			ps.check(v, p, problems)
		case s.Closed:
			*problems = append(*problems, fmt.Sprintf("unknown field %q%s", k, at(path)))
		default:
			s.Additional.check(v, p, problems)
		}
	}
}

// matches reports whether n is of the JSON type t, as the YAML library
// would decode it into a Go value of that type.
func matches(t string, n *yaml.Node) bool {
	switch t {
	case TypeObject:
		return n.Kind == yaml.MappingNode
	case TypeArray:
		return n.Kind == yaml.SequenceNode
	case TypeString:
		return n.Kind == yaml.ScalarNode
	case TypeInteger:
		return n.Kind == yaml.ScalarNode && n.Tag == "!!int"
	case TypeNumber:
		return n.Kind == yaml.ScalarNode && (n.Tag == "!!int" || n.Tag == "!!float")
	case TypeBoolean:
		return n.Kind == yaml.ScalarNode && n.Tag == "!!bool"
	default:
		return false
	}
}

func kindOf(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a sequence"
	default:
		return strconv.Quote(n.Value)
	}
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func where(path string) string {
	if path == "" {
		return "the options"
	}
	return path
}

func at(path string) string {
	if path == "" {
		return ""
	}
	return " at " + path
}
