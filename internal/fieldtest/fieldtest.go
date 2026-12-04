// Package fieldtest compares values field by field in tests, so that a
// failure names each differing field with both values and instants compare
// as instants. Import it only from _test.go files.
package fieldtest

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Assert fails tb unless got and want agree on every field, the unused zero
// ones included, as Diff describes.
func Assert[T any](tb testing.TB, what string, got, want T) {
	tb.Helper()
	if diffs := Diff(got, want); len(diffs) > 0 {
		tb.Fatalf("%s:\n\t%s", what, strings.Join(diffs, "\n\t"))
	}
}

// Equal reports whether a and b agree on every field, as Diff compares them.
func Equal[T any](a, b T) bool {
	return len(Diff(a, b)) == 0
}

// Diff describes each field where got and want differ, and is empty when
// they agree. It descends into structs whose fields are all exported, into
// what pointers point to and into slices of equal length, so only the
// differing leaf is named. Times compare with time.Time.Equal, so the
// location they are in does not matter, and a nil slice equals an empty one.
// Other values compare with reflect.DeepEqual.
func Diff[T any](got, want T) []string {
	return diffs("", reflect.ValueOf(&got).Elem(), reflect.ValueOf(&want).Elem())
}

func diffs(path string, got, want reflect.Value) []string {
	if sameValue(got, want) {
		return nil
	}
	if gs, ws, ok := exportedStructs(got, want); ok {
		var out []string
		for i := range gs.NumField() {
			name := gs.Type().Field(i).Name
			if path != "" {
				name = path + "." + name
			}
			out = append(out, diffs(name, gs.Field(i), ws.Field(i))...)
		}
		return out
	}
	if got.Kind() == reflect.Slice && got.Len() == want.Len() {
		var out []string
		for i := range got.Len() {
			out = append(out, diffs(fmt.Sprintf("%s[%d]", path, i), got.Index(i), want.Index(i))...)
		}
		return out
	}
	if path == "" {
		path = "value"
	}
	return []string{fmt.Sprintf("%s = %s, want %s", path, show(got), show(want))}
}

// exportedStructs returns the structs g and w hold when both are, or both
// point to, structs whose fields are all exported.
func exportedStructs(g, w reflect.Value) (gs, ws reflect.Value, ok bool) {
	if g.Kind() == reflect.Pointer {
		if g.IsNil() || w.IsNil() {
			return g, w, false
		}
		g, w = g.Elem(), w.Elem()
	}
	return g, w, g.Kind() == reflect.Struct && exportedOnly(g.Type())
}

func sameValue(a, b reflect.Value) bool {
	if a, ok := a.Interface().(time.Time); ok {
		b, ok := b.Interface().(time.Time)
		return ok && a.Equal(b)
	}
	if a.Kind() == reflect.Pointer {
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return sameValue(a.Elem(), b.Elem())
	}
	if a.Kind() == reflect.Slice {
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !sameValue(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	}
	if a.Kind() == reflect.Struct && exportedOnly(a.Type()) {
		for i := range a.NumField() {
			if !sameValue(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

func exportedOnly(t reflect.Type) bool {
	for i := range t.NumField() {
		if !t.Field(i).IsExported() {
			return false
		}
	}
	return true
}

// show prints v with what its pointers point to, field names included.
func show(v reflect.Value) string {
	switch {
	case v.Kind() == reflect.Pointer && !v.IsNil():
		return "&" + show(v.Elem())
	case v.Kind() == reflect.Slice && !v.IsNil():
		elems := make([]string, v.Len())
		for i := range elems {
			elems[i] = show(v.Index(i))
		}
		return "[" + strings.Join(elems, " ") + "]"
	case v.Kind() == reflect.Struct && exportedOnly(v.Type()):
		fields := make([]string, v.NumField())
		for i := range fields {
			fields[i] = v.Type().Field(i).Name + ":" + show(v.Field(i))
		}
		return "{" + strings.Join(fields, " ") + "}"
	}
	return fmt.Sprintf("%v", v.Interface())
}
