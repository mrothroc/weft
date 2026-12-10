package entity

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestContractCreateUpdateListDelete(t *testing.T) {
	p := newFullProvider(t)
	rec, err := p.Create(context.Background(), CreateOp{
		Kind: "item",
		Data: map[string]any{"scope_id": "s1", "title": "alpha", "status": "open", "priority": "low"},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Ref.Kind != "item" || rec.Ref.ID == "" || rec.Version == "" {
		t.Fatalf("record metadata incomplete: %+v", rec)
	}

	updated, err := p.Update(context.Background(), UpdateOp{
		Ref:            rec.Ref,
		Data:           map[string]any{"priority": "high"},
		IfMatchVersion: rec.Version,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if updated.Data["priority"] != "high" || updated.Version == rec.Version {
		t.Fatalf("update did not write data and advance version: %+v", updated)
	}

	out, err := p.List(context.Background(), ListOp{
		Kind:   "item",
		Filter: Filter{Predicates: []FieldPredicate{{Field: "scope_id", Op: OpEqual, Value: "s1"}}},
		Page:   Page{Limit: 10},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(out) != 1 || out[0].Ref != rec.Ref {
		t.Fatalf("list result mismatch: %+v", out)
	}

	if err := p.Delete(context.Background(), DeleteOp{Ref: rec.Ref}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := p.Get(context.Background(), GetOp{Ref: rec.Ref}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete err=%v want ErrNotFound", err)
	}
}

func TestContractLifecycleHistoryAndOCC(t *testing.T) {
	p := newFullProvider(t)
	rec, err := p.Create(context.Background(), CreateOp{Kind: "item", Data: map[string]any{"status": "open"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	moved, err := p.Transition(context.Background(), LifecycleOp{
		Ref:            rec.Ref,
		Stage:          "active",
		ActorID:        "actor-1",
		Reason:         "advance",
		IfMatchVersion: rec.Version,
		Extras:         map[string]any{"note": "ok"},
	})
	if err != nil {
		t.Fatalf("transition: %v", err)
	}
	if moved.Lifecycle != "active" || moved.Data["note"] != "ok" {
		t.Fatalf("transition result mismatch: %+v", moved)
	}

	hist, err := p.History(context.Background(), rec.Ref)
	if err != nil {
		t.Fatalf("history: %v", err)
	}
	if len(hist) != 1 || hist[0].FromStage != "open" || hist[0].ToStage != "active" {
		t.Fatalf("history mismatch: %+v", hist)
	}

	_, err = p.Update(context.Background(), UpdateOp{
		Ref:            rec.Ref,
		Data:           map[string]any{"priority": "low"},
		IfMatchVersion: rec.Version,
	})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update err=%v want ErrConflict", err)
	}
}

func TestContractFilterAndBatchUpdate(t *testing.T) {
	p := newFullProvider(t)
	old := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	recent := time.Date(2026, 5, 20, 9, 0, 0, 0, time.UTC)
	for _, payload := range []map[string]any{
		{"group_id": "g1", "seen_at": old, "status": "open"},
		{"group_id": "g1", "seen_at": recent, "status": "open"},
		{"group_id": "g2", "seen_at": old, "status": "open"},
	} {
		if _, err := p.Create(context.Background(), CreateOp{Kind: "item", Data: payload}); err != nil {
			t.Fatalf("create: %v", err)
		}
	}

	cutoff := time.Date(2026, 5, 10, 0, 0, 0, 0, time.UTC)
	out, err := p.List(context.Background(), ListOp{
		Kind: "item",
		Filter: Filter{Predicates: []FieldPredicate{
			{Field: "group_id", Op: OpEqual, Value: "g1"},
			{Field: "seen_at", Op: OpBefore, Value: cutoff},
		}},
	})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("expected one filtered result, got %d", len(out))
	}

	count, err := p.BatchUpdate(context.Background(), BatchUpdateOp{
		Kind:   "item",
		Filter: Filter{Predicates: []FieldPredicate{{Field: "group_id", Op: OpEqual, Value: "g1"}}},
		Data:   map[string]any{"status": "closed"},
	})
	if err != nil {
		t.Fatalf("batch update: %v", err)
	}
	if count != 2 {
		t.Fatalf("affected=%d want 2", count)
	}

	if _, err := p.BatchUpdate(context.Background(), BatchUpdateOp{Kind: "item", Filter: Filter{}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty batch filter err=%v want ErrInvalid", err)
	}
}

func TestContractActionProvider(t *testing.T) {
	p := newFullProvider(t)
	rec, err := p.Create(context.Background(), CreateOp{Kind: "item", Data: map[string]any{"status": "open"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	result, err := p.Action(context.Background(), ActionOp{
		Ref:            rec.Ref,
		Action:         "mark",
		Data:           map[string]any{"marker": "blue"},
		IfMatchVersion: rec.Version,
	})
	if err != nil {
		t.Fatalf("action: %v", err)
	}
	if result.Record == nil || result.Record.Data["marker"] != "blue" || result.Version == "" {
		t.Fatalf("action result mismatch: %+v", result)
	}

	if _, err := p.Action(context.Background(), ActionOp{Ref: rec.Ref}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty action err=%v want ErrInvalid", err)
	}
}

func TestContractValidationProvider(t *testing.T) {
	p := newFullProvider(t)
	rec, err := p.Create(context.Background(), CreateOp{Kind: "bundle", Data: map[string]any{"title": "alpha"}})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	result, err := p.Validate(context.Background(), ValidationOp{
		Operation: ValidationOperationCreate,
		Kind:      "bundle",
		Data:      map[string]any{"title": "alpha"},
	})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if len(result.Warnings) != 1 || result.Annotations["kind"] != "bundle" {
		t.Fatalf("validation result mismatch: %+v", result)
	}

	if _, err := p.Validate(context.Background(), ValidationOp{
		Operation: ValidationOperationCreate,
		Kind:      "bundle",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing title err=%v want ErrInvalid", err)
	}
	if _, err := p.Validate(context.Background(), ValidationOp{
		Operation: ValidationOperationUpdate,
		Ref:       Ref{Kind: "bundle", ID: "missing"},
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing record err=%v want ErrNotFound", err)
	}
	if _, err := p.Validate(context.Background(), ValidationOp{
		Operation:      ValidationOperationUpdate,
		Ref:            rec.Ref,
		Current:        &rec,
		IfMatchVersion: "stale",
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale validation err=%v want ErrConflict", err)
	}
	if _, err := p.Validate(context.Background(), ValidationOp{
		Operation: ValidationOperationCreate,
		Kind:      "bundle",
		Data:      map[string]any{"title": "alpha"},
		Extras:    map[string]any{"auth": "missing"},
	}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unauthorized err=%v want ErrUnauthorized", err)
	}
	if _, err := p.Validate(context.Background(), ValidationOp{
		Operation: ValidationOperationCreate,
		Kind:      "bundle",
		Data:      map[string]any{"title": "alpha"},
		Extras:    map[string]any{"scope": "closed"},
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("forbidden err=%v want ErrForbidden", err)
	}
	if _, err := p.Validate(context.Background(), ValidationOp{
		Operation: ValidationOperationCreate,
		Kind:      "note",
		Data:      map[string]any{"title": "alpha"},
	}); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("unsupported validation err=%v want ErrProviderUnavailable", err)
	}
}

func TestContractSentinelErrors(t *testing.T) {
	p := newFullProvider(t)

	if _, err := p.Get(context.Background(), GetOp{Ref: Ref{Kind: "item", ID: "missing"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get missing err=%v want ErrNotFound", err)
	}
	if _, err := p.Create(context.Background(), CreateOp{Kind: "ghost"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown kind err=%v want ErrInvalid", err)
	}
	rec, err := p.Create(context.Background(), CreateOp{Kind: "bundle", Data: map[string]any{"name": "b"}})
	if err != nil {
		t.Fatalf("create bundle: %v", err)
	}
	if _, err := p.Transition(context.Background(), LifecycleOp{Ref: rec.Ref, Stage: "active"}); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("unsupported lifecycle err=%v want ErrProviderUnavailable", err)
	}
	if _, err := p.Action(context.Background(), ActionOp{Ref: rec.Ref, Action: "mark"}); !errors.Is(err, ErrProviderUnavailable) {
		t.Fatalf("unsupported action err=%v want ErrProviderUnavailable", err)
	}
}

func TestContractKindsList(t *testing.T) {
	p := newFullProvider(t)
	got := p.Kinds()
	want := map[Kind]bool{"item": true, "bundle": true, "note": true}
	if len(got) != 3 {
		t.Fatalf("kinds len=%d want 3", len(got))
	}
	for _, k := range got {
		if !want[k] {
			t.Errorf("unexpected kind %q", k)
		}
	}
}
