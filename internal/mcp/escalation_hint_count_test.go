package mcp

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// escalationHintCountPattern extracts N from the pattern_guidance text the
// escalation-hint decorator appends: "ATTENTION: <N> escalation(s) pending
// human decision. Run ...".
var escalationHintCountPattern = regexp.MustCompile(`ATTENTION: (\d+) escalation`)

// readPendingList drives the real pending-list surface (worker `escalations` or
// daemon `list_escalations`) and decodes its JSON report.
func readPendingList(t *testing.T, tool Tool, action string) escalation.PendingReport {
	t.Helper()
	req := gomcp.CallToolRequest{}
	req.Params.Arguments = map[string]any{"action": action}
	res, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("read %s: %v", action, err)
	}
	if res == nil || res.IsError {
		t.Fatalf("read %s: %+v", action, res)
	}
	text, ok := res.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatalf("read %s: content[0] = %T, want TextContent", action, res.Content[0])
	}
	var report escalation.PendingReport
	if err := json.Unmarshal([]byte(text.Text), &report); err != nil {
		t.Fatalf("unmarshal %s: %v\nraw: %s", action, err, text.Text)
	}
	return report
}

// parseEscalationHintCount reads N out of a decorated result's
// pattern_guidance.guidance.
func parseEscalationHintCount(t *testing.T, result *gomcp.CallToolResult) int {
	t.Helper()
	if result == nil || len(result.Content) == 0 {
		t.Fatalf("decorated result has no content: %+v", result)
	}
	text, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		t.Fatalf("decorated content[0] = %T, want TextContent", result.Content[0])
	}
	var payload struct {
		PatternGuidance struct {
			Guidance string `json:"guidance"`
		} `json:"pattern_guidance"`
	}
	if err := json.Unmarshal([]byte(text.Text), &payload); err != nil {
		t.Fatalf("unmarshal decorated result: %v\nraw: %s", err, text.Text)
	}
	match := escalationHintCountPattern.FindStringSubmatch(payload.PatternGuidance.Guidance)
	if match == nil {
		t.Fatalf("pattern_guidance.guidance %q has no escalation count", payload.PatternGuidance.Guidance)
	}
	n, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatalf("parse escalation count %q: %v", match[1], err)
	}
	return n
}

// TestEscalationHintCountMatchesPendingList pins the acceptance criterion that
// the pending count on tool responses equals the list's count. The hint
// (LazyStore.CountPendingEscalations) and the list (PendingReader over
// ListPendingEscalations) must read the same pending set: two unresolved rows
// count, a resolved row does not.
func TestEscalationHintCountMatchesPendingList(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	created := time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC)

	// Seed a real store: two pending escalations and one resolved one.
	store, err := escalation.NewStore(path)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	pendingIDs := []string{"esc-pending-a", "esc-pending-b"}
	for i, id := range pendingIDs {
		if _, err := store.InsertEscalation(context.Background(), &escalation.Escalation{
			ID:        id,
			TaskID:    "task-" + id,
			Question:  "decide " + id,
			CreatedAt: created.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatalf("InsertEscalation %s: %v", id, err)
		}
	}
	if _, err := store.InsertEscalation(context.Background(), &escalation.Escalation{
		ID:         "esc-resolved",
		TaskID:     "task-resolved",
		Question:   "already answered",
		CreatedAt:  created,
		ResolvedAt: &created,
		Answer:     "done",
		ResolvedBy: "operator",
	}); err != nil {
		t.Fatalf("InsertEscalation resolved: %v", err)
	}

	// Wire the deps the way the server does.
	lazy := escalation.NewLazyStore(path)
	t.Cleanup(func() { _ = lazy.Close() })
	deps := DaemonToolDeps{ProjectRoot: root, EscalationProvider: lazy}
	deps.PendingEscalations = deps.PendingEscalationReader()

	daemonTool := NewDaemonToolWithDeps(nil, deps)
	workerTool := NewWorkerToolWithDeps(nil, deps, nil)
	tools := []Tool{daemonTool, workerTool}

	counter := detectEscalationHintCounter(tools)
	if counter == nil {
		t.Fatal("detectEscalationHintCounter returned nil; the daemon tool's LazyStore must provide CountPendingEscalations")
	}

	// The list surface the hint tells users to run.
	report := readPendingList(t, workerTool, workerEscalationsAction)
	if report.Count != 2 || len(report.Escalations) != 2 {
		t.Fatalf("pending list count = %d with %d records, want 2/2", report.Count, len(report.Escalations))
	}
	gotIDs := make([]string, 0, len(report.Escalations))
	for _, esc := range report.Escalations {
		gotIDs = append(gotIDs, esc.ID)
	}
	sort.Strings(gotIDs)
	wantIDs := slices.Clone(pendingIDs)
	sort.Strings(wantIDs)
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("pending list ids = %v, want %v (resolved row must be absent)", gotIDs, wantIDs)
	}

	// Decorate a real, non-skipped daemon response with the same counter.
	handler := wrapToolHandlerWithEscalationHint(daemonTool, daemonTool.Handle, counter)
	callList := func() *gomcp.CallToolResult {
		req := gomcp.CallToolRequest{}
		req.Params.Arguments = map[string]any{"action": "list_escalations"}
		res, err := handler(context.Background(), req)
		if err != nil {
			t.Fatalf("decorated handler: %v", err)
		}
		return res
	}

	hintCount := parseEscalationHintCount(t, callList())
	if hintCount != 2 {
		t.Fatalf("hint count = %d, want 2", hintCount)
	}
	if hintCount != report.Count {
		t.Fatalf("hint count %d != list count %d", hintCount, report.Count)
	}

	// Resolve one pending escalation; both surfaces must drop to 1.
	if _, err := store.ResolveEscalation(context.Background(), pendingIDs[0], "answer", "operator"); err != nil {
		t.Fatalf("ResolveEscalation: %v", err)
	}
	after := readPendingList(t, workerTool, workerEscalationsAction)
	if after.Count != 1 || len(after.Escalations) != 1 {
		t.Fatalf("after resolve: list count = %d with %d records, want 1/1", after.Count, len(after.Escalations))
	}
	if after.Escalations[0].ID != pendingIDs[1] {
		t.Fatalf("after resolve: remaining id = %q, want %q", after.Escalations[0].ID, pendingIDs[1])
	}

	hintAfter := parseEscalationHintCount(t, callList())
	if hintAfter != 1 {
		t.Fatalf("hint count after resolve = %d, want 1", hintAfter)
	}
	if hintAfter != after.Count {
		t.Fatalf("hint count after resolve %d != list count %d", hintAfter, after.Count)
	}
}
