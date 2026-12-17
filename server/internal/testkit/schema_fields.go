package testkit

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// JSONSchemaNode holds the structure used in schema parity checks.
type JSONSchemaNode struct {
	Type       any                       `json:"type"`
	Const      any                       `json:"const"`
	Enum       []string                  `json:"enum"`
	Required   []string                  `json:"required"`
	Properties map[string]JSONSchemaNode `json:"properties"`
	Items      *JSONSchemaNode           `json:"items"`
	OneOf      []JSONSchemaNode          `json:"oneOf"`
}

// CollectJSONStructFields returns every JSON field name accepted when unmarshaling into t,
// flattening anonymous embedded structs with the same shallow-field precedence as encoding/json.
func CollectJSONStructFields(t reflect.Type) map[string]bool {
	out := map[string]bool{}
	var walk func(rt reflect.Type)
	walk = func(rt reflect.Type) {
		for rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct {
			return
		}
		for i := range rt.NumField() {
			f := rt.Field(i)
			tag := f.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, _, _ := strings.Cut(tag, ",")
			if f.Anonymous && name == "" {
				walk(f.Type)
				continue
			}
			if !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			out[name] = true
		}
	}
	walk(t)
	return out
}

// SchemaItems returns the item schema of an array property.
func SchemaItems(t testing.TB, raw json.RawMessage, name string) JSONSchemaNode {
	t.Helper()
	var schema JSONSchemaNode
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	return schema.Properties[name].ItemSchema(t, name)
}

func (n JSONSchemaNode) ItemSchema(t testing.TB, name string) JSONSchemaNode {
	t.Helper()
	if n.Items == nil {
		t.Fatalf("missing %s.items", name)
	}
	return *n.Items
}

// CheckFields requires exactly one classification for every JSON field.
// Additional lists name fields intentionally omitted from the public schema.
func (n JSONSchemaNode) CheckFields(t testing.TB, rt reflect.Type, omitted ...string) {
	t.Helper()
	fields := CollectJSONStructFields(rt)
	counts := map[string]int{}
	for key := range n.Properties {
		counts[key]++
	}
	for _, group := range omitted {
		for _, key := range strings.Fields(group) {
			counts[key]++
		}
	}
	for key := range fields {
		if counts[key] != 1 {
			t.Errorf("%s field %q has %d classifications, want exactly one", rt, key, counts[key])
		}
	}
	for key := range counts {
		if !fields[key] {
			t.Errorf("%s has no JSON field %q", rt, key)
		}
	}
}

func (n JSONSchemaNode) CheckEnum(t testing.TB, name string, want []string, valid func(string) bool) {
	t.Helper()
	if !slices.Equal(slices.Sorted(slices.Values(n.Enum)), slices.Sorted(slices.Values(want))) {
		t.Errorf("%s enum = %v, want %v", name, n.Enum, want)
	}
	if valid != nil {
		for _, v := range n.Enum {
			if !valid(v) {
				t.Errorf("%s schema value %q rejected by Go", name, v)
			}
		}
	}
}

// Variants checks string alternatives and returns object variants by their required field.
func (n JSONSchemaNode) Variants(t testing.TB, name string, modes, keys []string) map[string]JSONSchemaNode {
	t.Helper()
	if len(n.OneOf) == 0 {
		t.Fatalf("%s missing oneOf", name)
	}
	var literals JSONSchemaNode
	objects := map[string]JSONSchemaNode{}
	for _, alt := range n.OneOf {
		switch {
		case alt.Type == "string":
			literals.Enum = append(literals.Enum, alt.Enum...)
		case alt.Type == "object" && len(alt.Required) == 1:
			key := alt.Required[0]
			objects[key] = alt.Properties[key]
		}
	}
	literals.CheckEnum(t, name, modes, nil)
	for _, key := range keys {
		if _, ok := objects[key]; !ok {
			t.Errorf("%s missing object variant for %q", name, key)
		}
	}
	return objects
}
