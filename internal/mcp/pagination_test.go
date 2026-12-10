package mcp

import (
	"testing"
)

func TestParsePagination_Defaults(t *testing.T) {
	p := ParsePagination(map[string]any{"action": "list"})
	if p.Limit != DefaultLimit {
		t.Errorf("Limit = %d, want %d", p.Limit, DefaultLimit)
	}
	if p.Offset != 0 {
		t.Errorf("Offset = %d, want 0", p.Offset)
	}
}

func TestParsePagination_ExplicitValues(t *testing.T) {
	p := ParsePagination(map[string]any{
		"limit":  float64(10),
		"offset": float64(20),
	})
	if p.Limit != 10 {
		t.Errorf("Limit = %d, want 10", p.Limit)
	}
	if p.Offset != 20 {
		t.Errorf("Offset = %d, want 20", p.Offset)
	}
}

func TestParsePagination_CapsAtMax(t *testing.T) {
	p := ParsePagination(map[string]any{
		"limit": float64(999),
	})
	if p.Limit != MaxLimit {
		t.Errorf("Limit = %d, want %d (MaxLimit)", p.Limit, MaxLimit)
	}
}

func TestParsePagination_ZeroLimit(t *testing.T) {
	p := ParsePagination(map[string]any{
		"limit": float64(0),
	})
	if p.Limit != DefaultLimit {
		t.Errorf("Limit = %d, want %d (DefaultLimit for zero)", p.Limit, DefaultLimit)
	}
}

func TestParsePagination_NegativeLimit(t *testing.T) {
	p := ParsePagination(map[string]any{
		"limit": float64(-5),
	})
	if p.Limit != DefaultLimit {
		t.Errorf("Limit = %d, want %d (DefaultLimit for negative)", p.Limit, DefaultLimit)
	}
}

func TestPaginatedResult_NoMore(t *testing.T) {
	items := []string{"a", "b", "c"}
	p := Pagination{Limit: 10, Offset: 0}

	result := BuildPaginatedResult(items, p)
	if result.Pagination.HasMore {
		t.Error("HasMore should be false when items < limit")
	}
	if result.Pagination.Count != 3 {
		t.Errorf("Count = %d, want 3", result.Pagination.Count)
	}
	if len(result.Items) != 3 {
		t.Errorf("Items length = %d, want 3", len(result.Items))
	}
}

func TestPaginatedResult_HasMore(t *testing.T) {
	// Simulate fetching limit+1 items (11 items with limit=10).
	items := make([]string, 11)
	for i := range items {
		items[i] = "item"
	}
	p := Pagination{Limit: 10, Offset: 0}

	result := BuildPaginatedResult(items, p)
	if !result.Pagination.HasMore {
		t.Error("HasMore should be true when items > limit")
	}
	if result.Pagination.Count != 10 {
		t.Errorf("Count = %d, want 10 (trimmed to limit)", result.Pagination.Count)
	}
	if len(result.Items) != 10 {
		t.Errorf("Items length = %d, want 10", len(result.Items))
	}
}

func TestPaginatedResult_ExactlyAtLimit(t *testing.T) {
	items := make([]string, 10)
	for i := range items {
		items[i] = "item"
	}
	p := Pagination{Limit: 10, Offset: 5}

	result := BuildPaginatedResult(items, p)
	if result.Pagination.HasMore {
		t.Error("HasMore should be false when items == limit (no extra item)")
	}
	if result.Pagination.Offset != 5 {
		t.Errorf("Offset = %d, want 5", result.Pagination.Offset)
	}
	if result.Pagination.Limit != 10 {
		t.Errorf("Limit = %d, want 10", result.Pagination.Limit)
	}
}

func TestPaginatedResult_NilSlice(t *testing.T) {
	var items []string
	p := Pagination{Limit: 10, Offset: 0}

	result := BuildPaginatedResult(items, p)
	if result.Items == nil {
		t.Error("Items should be non-nil empty slice, not nil")
	}
	if result.Pagination.Count != 0 {
		t.Errorf("Count = %d, want 0", result.Pagination.Count)
	}
}
