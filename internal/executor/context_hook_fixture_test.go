package executor

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/knowledge"
)

type fixtureContextPacket struct {
	Kind     string
	Subject  string
	Evidence []string
	Metadata map[string]string
}

type fixtureContextProvider struct {
	mu      sync.Mutex
	packets map[string][]fixtureContextPacket
}

func newFixtureContextProvider(packets ...fixtureContextPacket) *fixtureContextProvider {
	p := &fixtureContextProvider{packets: make(map[string][]fixtureContextPacket)}
	for _, packet := range packets {
		p.packets[packet.Subject] = append(p.packets[packet.Subject], cloneFixtureContextPacket(packet))
	}
	return p
}

func (p *fixtureContextProvider) Hydrate(ctx context.Context, subject string) ([]fixtureContextPacket, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	packets := p.packets[subject]
	out := make([]fixtureContextPacket, 0, len(packets))
	for _, packet := range packets {
		out = append(out, cloneFixtureContextPacket(packet))
	}
	return out, nil
}

func cloneFixtureContextPacket(packet fixtureContextPacket) fixtureContextPacket {
	out := packet
	out.Evidence = append([]string(nil), packet.Evidence...)
	if packet.Metadata != nil {
		out.Metadata = make(map[string]string, len(packet.Metadata))
		for k, v := range packet.Metadata {
			out.Metadata[k] = v
		}
	}
	return out
}

type widgetKnowledgeAdapter struct {
	provider *fixtureContextProvider
	sleep    time.Duration
}

var _ knowledge.ContextReader = (*widgetKnowledgeAdapter)(nil)

func (a *widgetKnowledgeAdapter) Context(ctx context.Context, op knowledge.ContextOp) (*knowledge.ContextResult, error) {
	if a.sleep > 0 {
		select {
		case <-time.After(a.sleep):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	packets, err := a.provider.Hydrate(ctx, op.Subject)
	if err != nil {
		return nil, err
	}
	items := make([]knowledge.ContextItem, 0, len(packets))
	for _, packet := range packets {
		metadata := make(map[string]any, len(packet.Metadata))
		for k, v := range packet.Metadata {
			metadata[k] = v
		}
		items = append(items, knowledge.ContextItem{
			ID:       packet.Subject + packet.Evidence[0],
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

func TestContextHook_FixtureProviderIntegration(t *testing.T) {
	provider := newFixtureContextProvider(
		fixtureContextPacket{
			Kind:     "widget-signal",
			Subject:  "w-context",
			Evidence: []string{"e1"},
			Metadata: map[string]string{"widget_id": "w-1"},
		},
		fixtureContextPacket{
			Kind:     "widget-rule",
			Subject:  "w-context",
			Evidence: []string{"e2"},
			Metadata: map[string]string{"widget_id": "w-2"},
		},
	)
	adapter := &widgetKnowledgeAdapter{provider: provider}
	quest := &Quest{}
	hook, err := NewContextHook([]ContextProvider{{Name: "widget-fixture", Provider: adapter}})
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "w-context"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 2 {
		t.Fatalf("knowledge count = %d, want 2: %+v", len(quest.Context.Knowledge), quest.Context.Knowledge)
	}
	items := knowledgeIDs(quest.Context.Knowledge)
	first := items["w-contexte1"]
	if first.Kind != "widget-signal" || first.Title != "w-context" || first.Summary != "e1" {
		t.Fatalf("first item = %+v, want widget-signal packet", first)
	}
	if got := first.Metadata["widget_id"]; got != "w-1" {
		t.Fatalf("widget_id = %v, want w-1", got)
	}
	if got := first.Metadata[providerAttributionMetaKey]; got != "widget-fixture" {
		t.Fatalf("provider metadata = %v, want widget-fixture", got)
	}
	second := items["w-contexte2"]
	if second.Kind != "widget-rule" || second.Summary != "e2" {
		t.Fatalf("second item = %+v, want widget-rule packet", second)
	}
}

func TestContextHook_FixtureProviderTimeout(t *testing.T) {
	provider := newFixtureContextProvider(fixtureContextPacket{
		Kind:     "widget-signal",
		Subject:  "w-timeout",
		Evidence: []string{"e1"},
	})
	adapter := &widgetKnowledgeAdapter{
		provider: provider,
		sleep:    200 * time.Millisecond,
	}
	quest := &Quest{}
	hook, err := NewContextHook(
		[]ContextProvider{{Name: "widget-fixture", Provider: adapter}},
		WithDefaultTimeout(20*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewContextHook: %v", err)
	}

	if err := hook.Enrich(context.Background(), quest, []ContextRequest{{Subject: "w-timeout"}}); err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if len(quest.Context.Knowledge) != 0 {
		t.Fatalf("knowledge = %+v, want empty after timeout", quest.Context.Knowledge)
	}
}
