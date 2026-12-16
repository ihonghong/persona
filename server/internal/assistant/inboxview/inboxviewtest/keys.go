// Package inboxviewtest checks Inbox JSON projections against their stored shapes.
//
//persona:layer testkit
package inboxviewtest

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// CheckListedPaths checks that the projection keeps every path outside its drop lists.
// It captures the original paths before projecting so that mutations cannot hide dropped paths.
func CheckListedPaths[T any](t testing.TB, original *T, project func() T, caseDrops []string, drops ...map[string]string) {
	t.Helper()
	all := jsonPaths(t, original)
	listed := jsonPaths(t, project())
	dropped := func(p string) (string, bool) {
		for {
			for _, group := range drops {
				if why, ok := group[p]; ok {
					return why, true
				}
			}
			if slices.Contains(caseDrops, p) {
				return "this case's", true
			}
			i := strings.LastIndexAny(p, ".[")
			if i < 0 {
				return "", false
			}
			p = p[:i]
		}
	}
	for _, p := range all {
		why, drop := dropped(p)
		switch in := slices.Contains(listed, p); {
		case drop && in:
			t.Errorf("listed() lists %s, which listedDrops leaves out (%s)", p, why)
		case !drop && !in:
			t.Errorf("listed() leaves out %s: list it, or add it to listedDrops with why the list does not carry it", p)
		}
	}
	for _, p := range listed {
		if !slices.Contains(all, p) {
			t.Errorf("listed() adds %s, which the item does not have", p)
		}
	}
}

// CheckKnownDrops checks that every declared omission is still a path in the original.
func CheckKnownDrops(t testing.TB, original any, drops map[string]string) {
	t.Helper()
	all := jsonPaths(t, original)
	for p := range drops {
		if !slices.Contains(all, p) {
			t.Errorf("listedDrops names %s, which InboxItem no longer has: drop the entry", p)
		}
	}
}

// RequireJSONPaths checks the keys the projection must compute in addition to copying fields.
func RequireJSONPaths(t testing.TB, projection any, keys ...string) {
	t.Helper()
	paths := jsonPaths(t, projection)
	for _, key := range keys {
		if !slices.Contains(paths, key) {
			t.Errorf("listed() does not write %s for the open item", key)
		}
	}
}

// FillExported recursively seeds every exported field reachable from a pointer to a struct.
func FillExported(t testing.TB, dst any) {
	t.Helper()
	v := reflect.ValueOf(dst).Elem()
	fillExported(t, v, v.Type().Name(), nil)
}

// fillExported sets v and every exported field under it to a value that encodes: strings "x", numbers 1, true, a
// fixed time, one element in each list and map (key "x"). A struct type met again under itself stays zero.
func fillExported(t testing.TB, v reflect.Value, path string, outer []reflect.Type) {
	t.Helper()
	if v.Type() == reflect.TypeFor[time.Time]() {
		v.Set(reflect.ValueOf(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)))
		return
	}
	if v.Type() == reflect.TypeFor[json.RawMessage]() {
		v.SetBytes([]byte(`"x"`))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.Pointer:
		if slices.Contains(outer, v.Type().Elem()) {
			return
		}
		v.Set(reflect.New(v.Type().Elem()))
		fillExported(t, v.Elem(), path, outer)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillExported(t, v.Index(0), path+"[]", outer)
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			t.Fatalf("%s: a map keyed by %s: teach fillExported its key", path, v.Type().Key())
		}
		e := reflect.New(v.Type().Elem()).Elem()
		fillExported(t, e, path+".x", outer)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(reflect.ValueOf("x").Convert(v.Type().Key()), e)
	case reflect.Struct:
		outer = append(outer, v.Type())
		for i := range v.NumField() {
			if f := v.Type().Field(i); f.IsExported() {
				fillExported(t, v.Field(i), path+"."+f.Name, outer)
			}
		}
	case reflect.Interface:
		if !reflect.TypeFor[string]().Implements(v.Type()) {
			t.Fatalf("%s: an interface a string does not satisfy: teach fillExported a value for it", path)
		}
		v.Set(reflect.ValueOf("x"))
	default:
		t.Fatalf("%s: a field of kind %s: teach fillExported a value for it", path, v.Kind())
	}
}

// jsonPaths are the key paths v encodes to: "agent.draft", "chain[].kind", "translations.x.subject", sorted.
func jsonPaths(t testing.TB, v any) []string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	paths := map[string]bool{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				p := k
				if prefix != "" {
					p = prefix + "." + k
				}
				paths[p] = true
				walk(p, e)
			}
		case []any:
			for _, e := range v {
				walk(prefix+"[]", e)
			}
		}
	}
	walk("", doc)
	return slices.Sorted(maps.Keys(paths))
}
