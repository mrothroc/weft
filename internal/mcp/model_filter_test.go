package mcp

import (
	"context"
	"testing"
)

type staticModelLister struct {
	models []AvailableModel
}

func (s *staticModelLister) ListModels(_ context.Context) ([]AvailableModel, error) {
	return append([]AvailableModel(nil), s.models...), nil
}

func TestFilteredModelCatalog_BlocksMatchingPatterns(t *testing.T) {
	inner := &staticModelLister{models: []AvailableModel{
		{Name: "claude-sonnet-4-6"},
		{Name: "gemini-3.1-pro"},
		{Name: "gemini-3-flash"},
		{Name: "gpt-5.4"},
		{Name: "gpt-5.4-mini"},
	}}

	catalog := NewFilteredModelCatalog(inner, []string{"gemini-*"})
	models, err := catalog.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	if len(models) != 3 {
		t.Fatalf("expected 3 models, got %d: %v", len(models), models)
	}
	for _, m := range models {
		if m.Name == "gemini-3.1-pro" || m.Name == "gemini-3-flash" {
			t.Errorf("blocked model %q should not appear", m.Name)
		}
	}
}

func TestFilteredModelCatalog_EmptyPatternsPassAll(t *testing.T) {
	inner := &staticModelLister{models: []AvailableModel{
		{Name: "claude-sonnet-4-6"},
		{Name: "gemini-3.1-pro"},
	}}

	catalog := NewFilteredModelCatalog(inner, nil)
	models, err := catalog.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(models))
	}
}

func TestFilteredModelCatalog_MultiplePatterns(t *testing.T) {
	inner := &staticModelLister{models: []AvailableModel{
		{Name: "claude-sonnet-4-6"},
		{Name: "gemini-3.1-pro"},
		{Name: "gpt-5.4"},
		{Name: "minimax-m2.7"},
		{Name: "kimi-k2.6"},
	}}

	catalog := NewFilteredModelCatalog(inner, []string{"gemini-*", "minimax-*", "kimi-*"})
	models, err := catalog.ListModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(models) != 2 {
		t.Fatalf("expected 2 models, got %d: %v", len(models), models)
	}
}
