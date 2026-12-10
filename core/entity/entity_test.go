package entity

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/apperrors"
)

// TestRef_IsZero verifies the Ref.IsZero predicate.
func TestRef_IsZero(t *testing.T) {
	cases := []struct {
		name string
		ref  Ref
		want bool
	}{
		{"zero value", Ref{}, true},
		{"kind only", Ref{Kind: "k"}, false},
		{"id only", Ref{ID: "i"}, false},
		{"both", Ref{Kind: "k", ID: "i"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ref.IsZero(); got != tc.want {
				t.Fatalf("IsZero()=%v want %v", got, tc.want)
			}
		})
	}
}

// TestFilter_IsEmpty verifies the Filter.IsEmpty predicate.
func TestFilter_IsEmpty(t *testing.T) {
	cases := []struct {
		name string
		f    Filter
		want bool
	}{
		{"zero", Filter{}, true},
		{"explicit empty slice", Filter{Predicates: []FieldPredicate{}}, true},
		{"one predicate", Filter{Predicates: []FieldPredicate{{Field: "x", Op: OpEqual, Value: 1}}}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.f.IsEmpty(); got != tc.want {
				t.Fatalf("IsEmpty()=%v want %v", got, tc.want)
			}
		})
	}
}

// TestOpConstants pins the Op string values. The wire format is part of
// the contract; renaming a constant changes the JSON shape.
func TestOpConstants(t *testing.T) {
	cases := map[Op]string{
		OpEqual:    "eq",
		OpNotEqual: "ne",
		OpBefore:   "before",
		OpAfter:    "after",
		OpIn:       "in",
	}
	for op, want := range cases {
		if string(op) != want {
			t.Errorf("Op %q=%q want %q", op, string(op), want)
		}
	}
}

// TestErrorSentinels verifies that the re-exported errors are
// errors.Is-identical to the apperrors source.
func TestErrorSentinels(t *testing.T) {
	cases := map[string]struct {
		got, want error
	}{
		"not_found":            {ErrNotFound, apperrors.ErrNotFound},
		"conflict":             {ErrConflict, apperrors.ErrConflict},
		"invalid":              {ErrInvalid, apperrors.ErrInvalid},
		"provider_unavailable": {ErrProviderUnavailable, apperrors.ErrServiceUnavailable},
		"unauthorized":         {ErrUnauthorized, apperrors.ErrUnauthorized},
		"service_unavailable":  {ErrServiceUnavailable, apperrors.ErrServiceUnavailable},
		"forbidden":            {ErrForbidden, apperrors.ErrForbidden},
		"queued":               {ErrQueued, apperrors.ErrQueued},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if !errors.Is(tc.got, tc.want) {
				t.Fatalf("entity error not Is(apperrors error)")
			}
		})
	}
}

func TestErrorCodeMappings(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code ErrorCode
	}{
		{"not_found", ErrNotFound, ErrorCodeNotFound},
		{"conflict", ErrConflict, ErrorCodeConflict},
		{"invalid", ErrInvalid, ErrorCodeInvalid},
		{"unauthorized", ErrUnauthorized, ErrorCodeUnauthorized},
		{"forbidden", ErrForbidden, ErrorCodeForbidden},
		{"provider_unavailable", ErrProviderUnavailable, ErrorCodeProviderUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotCode, ok := ErrorCodeFor(tc.err)
			if !ok {
				t.Fatalf("ErrorCodeFor(%v) ok=false", tc.err)
			}
			if gotCode != tc.code {
				t.Fatalf("ErrorCodeFor(%v)=%q want %q", tc.err, gotCode, tc.code)
			}
			gotErr, ok := ErrorForCode(tc.code)
			if !ok {
				t.Fatalf("ErrorForCode(%q) ok=false", tc.code)
			}
			if !errors.Is(gotErr, tc.err) {
				t.Fatalf("ErrorForCode(%q)=%v want Is(%v)", tc.code, gotErr, tc.err)
			}
		})
	}

	if _, ok := ErrorCodeFor(errors.New("plain")); ok {
		t.Fatal("ErrorCodeFor(plain) ok=true")
	}
	if _, ok := ErrorForCode("unknown"); ok {
		t.Fatal("ErrorForCode(unknown) ok=true")
	}
}

// TestJSONRoundTrip verifies every exported contract type survives a
// JSON marshal/unmarshal cycle. This is load-bearing: every contract
// value crosses the MCP/plugin JSON boundary in production.
func TestJSONRoundTrip(t *testing.T) {
	now := time.Date(2026, 5, 20, 8, 30, 0, 0, time.UTC)

	type roundTripCase struct {
		name string
		val  any
		make func() any // factory for unmarshal target
	}

	cases := []roundTripCase{
		{
			name: "Ref",
			val:  Ref{Kind: "k", ID: "i"},
			make: func() any { return &Ref{} },
		},
		{
			name: "Record",
			val: Record{
				Ref:       Ref{Kind: "k", ID: "i"},
				Data:      map[string]any{"a": "b", "n": float64(3)},
				Lifecycle: "stageA",
				Version:   "v1",
				CreatedAt: now,
				UpdatedAt: now,
			},
			make: func() any { return &Record{} },
		},
		{
			name: "CreateOp",
			val: CreateOp{
				Kind: "k",
				Data: map[string]any{"x": "y"},
			},
			make: func() any { return &CreateOp{} },
		},
		{
			name: "UpdateOp",
			val: UpdateOp{
				Ref:            Ref{Kind: "k", ID: "i"},
				Data:           map[string]any{"x": "y"},
				IfMatchVersion: "v1",
			},
			make: func() any { return &UpdateOp{} },
		},
		{
			name: "DeleteOp",
			val:  DeleteOp{Ref: Ref{Kind: "k", ID: "i"}},
			make: func() any { return &DeleteOp{} },
		},
		{
			name: "GetOp",
			val:  GetOp{Ref: Ref{Kind: "k", ID: "i"}},
			make: func() any { return &GetOp{} },
		},
		{
			name: "ListOp",
			val: ListOp{
				Kind: "k",
				Filter: Filter{Predicates: []FieldPredicate{
					{Field: "f", Op: OpEqual, Value: "v"},
				}},
				Page: Page{Limit: 10, Cursor: "c", SortBy: "f", SortDesc: true},
			},
			make: func() any { return &ListOp{} },
		},
		{
			name: "BatchUpdateOp",
			val: BatchUpdateOp{
				Kind:   "k",
				Filter: Filter{Predicates: []FieldPredicate{{Field: "f", Op: OpEqual, Value: "v"}}},
				Data:   map[string]any{"x": "y"},
			},
			make: func() any { return &BatchUpdateOp{} },
		},
		{
			name: "ActionOp",
			val: ActionOp{
				Ref:            Ref{Kind: "k", ID: "i"},
				Action:         "mark",
				Data:           map[string]any{"x": "y"},
				IfMatchVersion: "v1",
			},
			make: func() any { return &ActionOp{} },
		},
		{
			name: "ActionResult",
			val: ActionResult{
				Ref:     Ref{Kind: "k", ID: "i"},
				Record:  &Record{Ref: Ref{Kind: "k", ID: "i"}, Data: map[string]any{"x": "y"}, Version: "v2", CreatedAt: now, UpdatedAt: now},
				Data:    map[string]any{"ok": true},
				Version: "v2",
			},
			make: func() any { return &ActionResult{} },
		},
		{
			name: "Filter",
			val: Filter{Predicates: []FieldPredicate{
				{Field: "f", Op: OpIn, Value: []any{"a", "b"}},
			}},
			make: func() any { return &Filter{} },
		},
		{
			name: "FieldPredicate",
			val:  FieldPredicate{Field: "f", Op: OpEqual, Value: "v"},
			make: func() any { return &FieldPredicate{} },
		},
		{
			name: "Page",
			val:  Page{Limit: 5, Cursor: "c", SortBy: "f", SortDesc: false},
			make: func() any { return &Page{} },
		},
		{
			name: "LifecycleOp",
			val: LifecycleOp{
				Ref:            Ref{Kind: "k", ID: "i"},
				Stage:          "stageB",
				ActorID:        "agent-1",
				Reason:         "moved on",
				IfMatchVersion: "v1",
				Extras:         map[string]any{"e": "1"},
			},
			make: func() any { return &LifecycleOp{} },
		},
		{
			name: "ValidationOp",
			val: ValidationOp{
				Operation:      ValidationOperationTransition,
				Kind:           "k",
				Ref:            Ref{Kind: "k", ID: "i"},
				Data:           map[string]any{"x": "y"},
				Action:         "mark",
				Stage:          "stageB",
				Current:        &Record{Ref: Ref{Kind: "k", ID: "i"}, Data: map[string]any{"x": "old"}, Version: "v1", CreatedAt: now, UpdatedAt: now},
				IfMatchVersion: "v1",
				Extras:         map[string]any{"e": "1"},
			},
			make: func() any { return &ValidationOp{} },
		},
		{
			name: "ValidationIssue",
			val: ValidationIssue{
				Field:   "label",
				Code:    "short",
				Message: "label is short",
				Details: map[string]any{"min": float64(3)},
			},
			make: func() any { return &ValidationIssue{} },
		},
		{
			name: "ValidationResult",
			val: ValidationResult{
				Warnings:    []ValidationIssue{{Field: "label", Code: "short", Message: "label is short"}},
				Annotations: map[string]any{"normalized": true},
			},
			make: func() any { return &ValidationResult{} },
		},
		{
			name: "Transition",
			val: Transition{
				Ref:       Ref{Kind: "k", ID: "i"},
				FromStage: "a",
				ToStage:   "b",
				ActorID:   "agent-1",
				Reason:    "moved on",
				At:        now,
			},
			make: func() any { return &Transition{} },
		},
		{
			name: "Capabilities",
			val:  Capabilities{Create: true, Get: true, List: true, Update: true, Delete: true, BatchUpdate: true, Action: true, Lifecycle: true, History: true, Validate: true},
			make: func() any { return &Capabilities{} },
		},
		{
			name: "ErrorEnvelope",
			val: ErrorEnvelope{
				Code:    ErrorCodeProviderUnavailable,
				Message: "provider unavailable",
				Details: map[string]any{"kind": "k"},
			},
			make: func() any { return &ErrorEnvelope{} },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.val)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			got := tc.make()
			if err := json.Unmarshal(data, got); err != nil {
				t.Fatalf("unmarshal: %v\nraw=%s", err, string(data))
			}
			// Compare via the underlying type, not the pointer.
			gotVal := reflect.ValueOf(got).Elem().Interface()
			if !reflect.DeepEqual(tc.val, gotVal) {
				t.Fatalf("round trip mismatch\ngot:  %#v\nwant: %#v\nraw=%s", gotVal, tc.val, string(data))
			}
		})
	}
}
