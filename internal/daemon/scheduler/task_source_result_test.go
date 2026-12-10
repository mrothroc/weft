package scheduler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestLocalTaskSourceNamedResult(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	updater := &mockTaskUpdater{}
	publisher := &mockPublisher{}
	src := NewLocalTaskSource(&mockClaimer{}, updater, &mockEscalationCreator{})
	src.SetEventPublisher(publisher)
	ref := &executor.WorkspaceResultRef{RepositoryCommonDir: t.TempDir(), Branch: "refs/heads/weft/lease/fixture", BaseCommit: strings.Repeat("a", 40), HeadCommit: strings.Repeat("b", 40)}
	if err := src.Complete(context.Background(), "fixture", executor.RunResult{Success: true, WorkspaceResultRef: ref}); err != nil {
		t.Fatal(err)
	}
	if len(updater.completeCalls) != 1 || len(publisher.events) != 1 {
		t.Fatal("missing durable summary or completion event")
	}
	for _, value := range []string{ref.RepositoryCommonDir, ref.Branch, ref.BaseCommit, ref.HeadCommit} {
		if !strings.Contains(updater.completeCalls[0].summary, value) {
			t.Errorf("terminal report omitted delivery %s: %s", value, updater.completeCalls[0].summary)
		}
	}
	// Read the public JSON rather than relying on an in-memory event pointer.
	raw, err := json.Marshal(publisher.events[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "workspace_result_ref") {
		t.Fatalf("event omitted result: %s", raw)
	}
	for _, value := range []string{ref.RepositoryCommonDir, ref.Branch, ref.BaseCommit, ref.HeadCommit} {
		if !strings.Contains(string(raw), value) {
			t.Errorf("event omitted delivery %s: %s", value, raw)
		}
	}
}
