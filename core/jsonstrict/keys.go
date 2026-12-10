package jsonstrict

import (
	"reflect"
	"sort"
)

// KeysOf returns sorted JSON member names using Decode's field-selection rules.
// Pointer layers are unwrapped. The returned slice belongs to the caller;
// nil, nonstruct and cyclic pointer types panic because they indicate
// programmer misuse.
func KeysOf(t reflect.Type) []string {
	if t == nil {
		panic("jsonstrict.KeysOf requires a struct type")
	}
	seen := map[reflect.Type]bool{}
	for t.Kind() == reflect.Pointer {
		if seen[t] {
			panic("jsonstrict.KeysOf requires a struct type")
		}
		seen[t] = true
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		panic("jsonstrict.KeysOf requires a struct type")
	}
	fields := fieldsFor(t)
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
