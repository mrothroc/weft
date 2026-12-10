package jsonstrict

import (
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"
)

func TestDeepValidationAllocation(t *testing.T) {
	// This is about 210 KB on the wire. Accumulating full paths at every
	// level costs over 200 MB; a segment stack stays comfortably below 16 MB.
	const depth = 2000
	raw := []byte(strings.Repeat(`{"`+strings.Repeat("k", 100)+`":`, depth) + `true` + strings.Repeat(`}`, depth))
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := Validate(raw, WithMaxDepth(depth))
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("allocated %d bytes for %d wire bytes", allocated, len(raw))
	if allocated > 16<<20 {
		t.Fatalf("deep validation allocated %d bytes for %d wire bytes; limit %d", allocated, len(raw), 16<<20)
	}
}

type wrappedSlice []leaf
type wrappedMap map[string]leaf
type wrappedScalar bool
type wrappedText string

var customCalls int

func customLeaf(raw []byte) error                       { customCalls++; return json.Unmarshal(raw, new(leaf)) }
func (w *wrappedSlice) UnmarshalJSON(raw []byte) error  { return customLeaf(raw) }
func (w *wrappedMap) UnmarshalJSON(raw []byte) error    { return customLeaf(raw) }
func (w *wrappedScalar) UnmarshalJSON(raw []byte) error { return customLeaf(raw) }
func (w *wrappedText) UnmarshalText(_ []byte) error     { customCalls++; return nil }

func TestUnsupportedCustomRepresentations(t *testing.T) {
	for _, tc := range []struct {
		name, raw string
		out       any
	}{
		{"slice", `{"Allowed":true,"extra":1}`, new(wrappedSlice)},
		{"map", `{"Allowed":true,"extra":1}`, new(wrappedMap)},
		{"scalar", `{"Allowed":true,"extra":1}`, new(wrappedScalar)},
		{"text", `"opaque"`, new(wrappedText)},
		{"null", `null`, new(wrappedScalar)},
		{"nested", `{"wrapped":{"Allowed":true,"extra":1}}`, new(struct {
			Wrapped wrappedSlice `json:"wrapped"`
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			customCalls = 0
			err := Decode([]byte(tc.raw), tc.out)
			var strict *Error
			if !errors.As(err, &strict) || strict.Rule != "custom_representation" {
				t.Fatalf("expected custom_representation: %v", err)
			}
			if customCalls != 0 {
				t.Fatalf("invoked unsupported decoder %d times", customCalls)
			}
		})
	}
}

func TestLazyErrorPaths(t *testing.T) {
	var out struct {
		Rows []leaf `json:"rows"`
	}
	err := Decode([]byte(`{"rows":[{"Allowed":true}]}`), &out)
	var strict *Error
	if !errors.As(err, &strict) || strict.Path != "$.rows[0].Allowed" {
		t.Fatalf("path lost: %v", err)
	}
	err = Validate([]byte(`{"rows":[{"a":0,"A":1}]}`))
	if !errors.As(err, &strict) || strict.Path != "$.rows[0]" {
		t.Fatalf("collision path lost: %v", err)
	}
}
