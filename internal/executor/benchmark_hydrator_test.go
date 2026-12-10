package executor_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/knowledge"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/testutil/fixture"
	fixturertexecutor "wefthq.dev/weft/internal/testutil/fixture/runtimeexecutor"
)

var (
	benchmarkQuest      *executor.Quest
	benchmarkHydrateErr error
)

func BenchmarkMapHydrator_Hydrate(b *testing.B) {
	b.ReportAllocs()
	ctx := context.Background()
	hydrator := executor.NewMapHydrator()
	contextMap := map[string]any{
		"task_id":          "widget-map-1",
		"task_title":       "Map widget",
		"task_description": "Hydrate a widget-shaped task",
		"task_status":      "ready",
		"task_priority":    "high",
		"knowledge": []map[string]any{
			{
				"id":      "k-1",
				"kind":    "widget-signal",
				"title":   "Widget signal",
				"summary": "in-memory context",
				"path":    "fixture://widget-map-1",
			},
		},
		"verification": []map[string]any{
			{
				"command":     "go test ./internal/executor",
				"description": "executor package tests",
				"timeout":     "30s",
			},
		},
		"widget.color": "blue",
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchmarkQuest, benchmarkHydrateErr = hydrator.Hydrate(ctx, contextMap)
		if benchmarkHydrateErr != nil {
			b.Fatalf("Hydrate: %v", benchmarkHydrateErr)
		}
	}
}

func BenchmarkFixtureHydrator_Hydrate(b *testing.B) {
	b.ReportAllocs()
	ctx := context.Background()
	hydrator := fixturertexecutor.NewHydrator()
	payload, err := json.Marshal(fixture.NewWidget("widget-fixture-1", "Fixture widget", "green"))
	if err != nil {
		b.Fatalf("Marshal: %v", err)
	}
	contextMap := map[string]any{
		"work_item_kind":    fixture.EntityKindWidget,
		"work_item_payload": json.RawMessage(payload),
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		benchmarkQuest, benchmarkHydrateErr = hydrator.Hydrate(ctx, contextMap)
		if benchmarkHydrateErr != nil {
			b.Fatalf("Hydrate: %v", benchmarkHydrateErr)
		}
	}
}

func BenchmarkContextHook_EnrichHappyPath(b *testing.B) {
	b.ReportAllocs()
	ctx := context.Background()
	provider := fixture.NewContextProvider(fixture.ContextPacket{
		Kind:     "widget-signal",
		Subject:  "widget-hook-1",
		Evidence: []string{"e1"},
		Metadata: map[string]string{"widget_id": "widget-hook-1"},
	})
	hook, err := executor.NewContextHook([]executor.ContextProvider{
		{Name: "widget-fixture", Provider: &benchmarkKnowledgeProvider{provider: provider}},
	})
	if err != nil {
		b.Fatalf("NewContextHook: %v", err)
	}
	requests := []executor.ContextRequest{{Subject: "widget-hook-1", Kind: fixture.EntityKindWidget}}
	quest := &executor.Quest{}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		quest.Context.Knowledge = quest.Context.Knowledge[:0]
		benchmarkHydrateErr = hook.Enrich(ctx, quest, requests)
		if benchmarkHydrateErr != nil {
			b.Fatalf("Enrich: %v", benchmarkHydrateErr)
		}
	}
	benchmarkQuest = quest
}

type benchmarkKnowledgeProvider struct {
	provider *fixture.ContextProvider
}

var _ knowledge.ContextReader = (*benchmarkKnowledgeProvider)(nil)

func (p *benchmarkKnowledgeProvider) Context(ctx context.Context, op knowledge.ContextOp) (*knowledge.ContextResult, error) {
	packets, err := p.provider.Hydrate(ctx, op.Subject)
	if err != nil {
		return nil, err
	}
	items := make([]knowledge.ContextItem, 0, len(packets))
	for _, packet := range packets {
		metadata := make(map[string]any, len(packet.Metadata))
		for key, value := range packet.Metadata {
			metadata[key] = value
		}
		items = append(items, knowledge.ContextItem{
			ID:       packet.Subject + ":" + strings.Join(packet.Evidence, ","),
			Kind:     packet.Kind,
			Title:    packet.Subject,
			Summary:  strings.Join(packet.Evidence, ","),
			Metadata: metadata,
		})
	}
	return &knowledge.ContextResult{
		Subject: op.Subject,
		Items:   items,
	}, nil
}
