package weftlocal

import (
	"context"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/escalation"
)

// TestResolveEscalation_CoalescesCanonicalAndLegacyID pins the id-flag
// convention on resolve_escalation: the escalation resolves whether the id
// arrives under the canonical escalation_id or the legacy bare `id` key, and
// the canonical wins when both are supplied. Mirrors the cloud plugin so a
// `weft tasks resolve_escalation <id>` script behaves identically on either
// plugin.
func TestResolveEscalation_CoalescesCanonicalAndLegacyID(t *testing.T) {
	ctx := context.Background()

	newEscalationID := func(t *testing.T, p *Plugin) string {
		t.Helper()
		esc, err := testConcreteEscalationStore(t, p).CreateEscalation(ctx, &escalation.Escalation{
			TaskID:   "task-1",
			Question: "Proceed?",
			Options:  []string{"yes", "no"},
		})
		if err != nil {
			t.Fatalf("create escalation: %v", err)
		}
		return esc.ID
	}

	t.Run("canonical escalation_id", func(t *testing.T) {
		p := testPluginWithEscalationStore(t)
		id := newEscalationID(t, p)
		if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "resolve_escalation", "escalation_id": id, "answer": "yes",
		})); err != nil {
			t.Fatalf("resolve via escalation_id: %v", err)
		}
		assertResolved(t, p, id)
	})

	t.Run("legacy id alias", func(t *testing.T) {
		p := testPluginWithEscalationStore(t)
		id := newEscalationID(t, p)
		if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "resolve_escalation", "id": id, "answer": "yes",
		})); err != nil {
			t.Fatalf("resolve via legacy id: %v", err)
		}
		assertResolved(t, p, id)
	})

	t.Run("canonical wins over legacy", func(t *testing.T) {
		p := testPluginWithEscalationStore(t)
		id := newEscalationID(t, p)
		if _, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "resolve_escalation", "escalation_id": id, "id": "does-not-exist", "answer": "yes",
		})); err != nil {
			t.Fatalf("resolve with both keys: %v", err)
		}
		assertResolved(t, p, id)
	})

	t.Run("neither id key is an error", func(t *testing.T) {
		p := testPluginWithEscalationStore(t)
		_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "resolve_escalation", "answer": "yes",
		}))
		// The refusal names the canonical schema field; the legacy `id` key is
		// still accepted as an alias (the sibling subtests pin that).
		if err == nil || !strings.Contains(err.Error(), "missing required field: escalation_id") {
			t.Fatalf("missing id: want escalation_id error, got %v", err)
		}
	})
}

func assertResolved(t *testing.T, p *Plugin, id string) {
	t.Helper()
	esc, err := testConcreteEscalationStore(t, p).GetEscalation(context.Background(), id)
	if err != nil {
		t.Fatalf("get escalation %s: %v", id, err)
	}
	if esc == nil {
		t.Fatalf("escalation %s not found after resolve", id)
	}
	if esc.ResolvedAt == nil {
		t.Fatalf("escalation %s has nil ResolvedAt; want resolved", id)
	}
	if esc.Answer != "yes" {
		t.Fatalf("escalation %s answer = %q, want yes", id, esc.Answer)
	}
}
