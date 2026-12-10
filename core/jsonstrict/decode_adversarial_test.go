package jsonstrict

import (
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"
)

type recursiveTree map[string]recursiveTree

func TestRecursiveDecodeAllocation(t *testing.T) {
	const depth = 2000
	key := strings.Repeat("k", 100)
	raw := []byte(strings.Repeat(`{"`+key+`":`, depth) + `{}` + strings.Repeat(`}`, depth))
	runtime.GC()
	var before, after runtime.MemStats
	var out recursiveTree
	runtime.ReadMemStats(&before)
	err := Decode(raw, &out, WithMaxDepth(depth))
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	allocated := after.TotalAlloc - before.TotalAlloc
	t.Logf("typed Decode allocated %d bytes for %d wire bytes", allocated, len(raw))
	if allocated > 16<<20 {
		t.Fatalf("recursive Decode allocated %d bytes; limit %d", allocated, 16<<20)
	}
	for level := 0; level < depth; level++ {
		if len(out) != 1 {
			t.Fatalf("lost level %d", level)
		}
		out = out[key]
	}
	if len(out) != 0 {
		t.Fatal("lost terminal object")
	}
}

type arrayStruct struct {
	Allowed bool `json:"allowed"`
}

var arrayStructCalls int

func (s *arrayStruct) UnmarshalJSON(raw []byte) error {
	arrayStructCalls++
	var values []leaf
	return json.Unmarshal(raw, &values)
}

func TestCustomStructArrayRepresentation(t *testing.T) {
	for _, raw := range []string{`[{"Allowed":true,"extra":1}]`, `[{"allowed":true}]`, `[]`} {
		arrayStructCalls = 0
		err := Decode([]byte(raw), new(arrayStruct))
		var strict *Error
		if !errors.As(err, &strict) || strict.Rule != "custom_representation" {
			t.Fatalf("array representation accepted: %v", err)
		}
		if arrayStructCalls != 0 {
			t.Fatalf("unsupported decoder invoked %d times", arrayStructCalls)
		}
	}
	var wire []leaf
	if err := Decode([]byte(`[{"allowed":true}]`), &wire); err != nil || len(wire) != 1 || !wire[0].Allowed {
		t.Fatalf("explicit array DTO: %v %+v", err, wire)
	}
	if err := Decode([]byte(`[{"Allowed":true,"extra":1}]`), &wire); err == nil {
		t.Fatal("explicit DTO accepted invalid fields")
	}
	var scalar time.Time
	if err := Decode([]byte(`"2026-01-01T00:00:00Z"`), &scalar); err != nil || scalar.IsZero() {
		t.Fatalf("supported scalar representation: %v", err)
	}
}

func TestSchemaViewPreservesOpaqueNumbers(t *testing.T) {
	// Opaque JSON numbers need not fit float64. Building the schema view must
	// neither refuse them nor round the bytes assigned to the raw destination.
	input := []byte(`{"quantity":1e10000,"integer":9007199254740993}`)
	var out json.RawMessage
	if err := Decode(input, &out); err != nil {
		t.Fatal(err)
	}
	if string(out) != string(input) {
		t.Fatalf("opaque numbers changed: %s", out)
	}
}
