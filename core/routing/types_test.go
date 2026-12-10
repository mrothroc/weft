package routing

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// TestVerb_StableValues regression-protects the wire-level Verb constant
// strings. A drift here would break every plugin that pattern-matches on the
// verb names — and the CLI/MCP catalog the contract feeds.
func TestVerb_StableValues(t *testing.T) {
	cases := []struct {
		verb Verb
		want string
	}{
		{VerbCreate, "create"},
		{VerbList, "list"},
		{VerbGet, "get"},
		{VerbUpdate, "update"},
		{VerbDelete, "delete"},
		{VerbAction, "action"},
	}
	for _, c := range cases {
		if string(c.verb) != c.want {
			t.Errorf("verb %v = %q, want %q", c.verb, string(c.verb), c.want)
		}
	}
}

// TestAllVerbs_CanonicalOrder asserts AllVerbs returns every verb in the
// canonical order. This ordering is part of the contract — composition tests
// in downstream packages may rely on it for deterministic output.
func TestAllVerbs_CanonicalOrder(t *testing.T) {
	got := AllVerbs()
	want := []Verb{VerbCreate, VerbList, VerbGet, VerbUpdate, VerbDelete, VerbAction}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AllVerbs() = %v, want %v", got, want)
	}
}

// TestAllVerbs_FreshAllocation confirms each AllVerbs call returns a fresh
// slice so callers may safely mutate the result without affecting subsequent
// callers. The contract documents this.
func TestAllVerbs_FreshAllocation(t *testing.T) {
	a := AllVerbs()
	b := AllVerbs()
	a[0] = "MUTATED"
	if b[0] == "MUTATED" {
		t.Fatal("AllVerbs returned slices sharing storage; mutation must not propagate")
	}
}

// TestNewSimpleRoute_MinimumViable asserts the trivial-case constructor
// produces a Route with the supplied Name and Dispatcher and no other state.
func TestNewSimpleRoute_MinimumViable(t *testing.T) {
	r := NewSimpleRoute("x", func(_ context.Context, _ Invocation) (json.RawMessage, error) {
		return nil, nil
	})
	if r.Name != "x" {
		t.Errorf("NewSimpleRoute Name = %q, want x", r.Name)
	}
	if r.Dispatcher == nil {
		t.Fatal("NewSimpleRoute Dispatcher is nil")
	}
	if r.Owner != "" || r.Verbs != nil || r.Schema != nil || r.Description != "" {
		t.Errorf("NewSimpleRoute populated unexpected fields: %+v", r)
	}
}
