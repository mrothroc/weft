package mcp

import (
	"context"
	"encoding/json"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// actionEnumOf reads the action enum declared by a tool's Definition. It fails
// the test if the tool has no action property or enum.
func actionEnumOf(t *testing.T, def gomcp.Tool) []string {
	t.Helper()
	actionProp, ok := def.InputSchema.Properties["action"]
	if !ok {
		t.Fatalf("tool %q has no action property", def.Name)
	}
	actionMap, ok := actionProp.(map[string]interface{})
	if !ok {
		t.Fatalf("tool %q action property is not a map: %T", def.Name, actionProp)
	}
	enum, ok := actionEnumStrings(actionMap["enum"])
	if !ok {
		t.Fatalf("tool %q action has no string enum: %v", def.Name, actionMap["enum"])
	}
	return enum
}

// TestWorkerTool_EnumExcludesLifecycle is the design §5 assertion: the MCP
// worker tool is observe-only. Its action enum MUST advertise `list` and MUST
// NOT advertise `start` or `stop` — giving an AI agent worker lifecycle would
// let it create paid compute and kill processes a human started in their own
// terminal.
func TestWorkerTool_EnumExcludesLifecycle(t *testing.T) {
	enum := actionEnumOf(t, NewWorkerTool().Definition())

	has := func(a string) bool {
		for _, e := range enum {
			if e == a {
				return true
			}
		}
		return false
	}

	if !has("list") {
		t.Fatalf("worker tool action enum must include %q; got %v", "list", enum)
	}
	for _, forbidden := range []string{"start", "stop"} {
		if has(forbidden) {
			t.Fatalf("worker tool action enum must EXCLUDE %q (no lifecycle over MCP); got %v", forbidden, enum)
		}
	}
}

// TestWorkerTool_ListReturnsRoster verifies action=list returns the SAME roster
// the CLI produces: rows carrying location/mode/state. Entries are injected via
// the tool's registry seam so the test is hermetic (no real ~/.weft registry),
// while production reads the real runtime registry.
func TestWorkerTool_ListReturnsRoster(t *testing.T) {
	tool := NewWorkerTool()
	tool.entries = func() ([]runtimeregistry.Entry, error) {
		return []runtimeregistry.Entry{
			// A negative PID fails FindProcess, so state renders deterministically
			// (dead) without depending on a live process on the test host.
			{WorkerID: "worker-alpha", PID: -1, Mode: runtimeregistry.ModeForeground, ProjectRoot: t.TempDir()},
			{WorkerID: "worker-bravo", PID: -1, Mode: runtimeregistry.ModeHeadless, ProjectRoot: t.TempDir()},
		}, nil
	}

	req := gomcp.CallToolRequest{}
	req.Params.Name = "worker"
	req.Params.Arguments = map[string]any{"action": "list"}
	res, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.IsError {
		t.Fatalf("Handle returned an error result: %s", res.Content[0].(gomcp.TextContent).Text)
	}

	var payload struct {
		Workers []struct {
			WorkerID string `json:"worker_id"`
			Location string `json:"location"`
			Mode     string `json:"mode"`
			State    string `json:"state"`
			Evidence string `json:"evidence_level"`
			Shape    string `json:"shape"`
		} `json:"workers"`
		Count int `json:"count"`
	}
	text := res.Content[0].(gomcp.TextContent).Text
	if err := json.Unmarshal([]byte(text), &payload); err != nil {
		t.Fatalf("decode result %q: %v", text, err)
	}

	if payload.Count != 2 || len(payload.Workers) != 2 {
		t.Fatalf("want 2 workers, got count=%d rows=%d: %s", payload.Count, len(payload.Workers), text)
	}
	// Rows are sorted by worker id (roster.Build guarantees this).
	if payload.Workers[0].WorkerID != "worker-alpha" || payload.Workers[1].WorkerID != "worker-bravo" {
		t.Fatalf("rows not in expected order: %s", text)
	}
	for _, w := range payload.Workers {
		if w.Mode == "" || w.State != "dead" || w.Evidence != "verified_local" {
			t.Fatalf("worker %q want dead / verified_local with mode: %+v", w.WorkerID, w)
		}
		if w.Location != "local" {
			t.Fatalf("worker %q location = %q, want local", w.WorkerID, w.Location)
		}
	}
}

// TestWorkerTool_ListFiltersByWorkerID verifies the optional worker_id param
// restricts the roster to a single worker.
func TestWorkerTool_ListFiltersByWorkerID(t *testing.T) {
	tool := NewWorkerTool()
	tool.entries = func() ([]runtimeregistry.Entry, error) {
		return []runtimeregistry.Entry{
			{WorkerID: "worker-alpha", PID: 0, Mode: runtimeregistry.ModeForeground, ProjectRoot: t.TempDir()},
			{WorkerID: "worker-bravo", PID: 0, Mode: runtimeregistry.ModeHeadless, ProjectRoot: t.TempDir()},
		}, nil
	}

	req := gomcp.CallToolRequest{}
	req.Params.Name = "worker"
	req.Params.Arguments = map[string]any{"action": "list", "worker_id": "worker-bravo"}
	res, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if res.IsError {
		t.Fatalf("Handle error result: %s", res.Content[0].(gomcp.TextContent).Text)
	}

	var payload struct {
		Workers []struct {
			WorkerID string `json:"worker_id"`
		} `json:"workers"`
		Count int `json:"count"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].(gomcp.TextContent).Text), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if payload.Count != 1 || len(payload.Workers) != 1 || payload.Workers[0].WorkerID != "worker-bravo" {
		t.Fatalf("worker_id filter want single worker-bravo, got %+v", payload)
	}
}

// TestWorkerTool_UnknownAction rejects any action outside the observe-only enum
// (e.g. an attempt to invoke start/stop) with an error result rather than
// silently succeeding.
func TestWorkerTool_UnknownAction(t *testing.T) {
	tool := NewWorkerTool()
	req := gomcp.CallToolRequest{}
	req.Params.Name = "worker"
	req.Params.Arguments = map[string]any{"action": "stop"}
	res, err := tool.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected error result for unknown action=stop, got success: %s", res.Content[0].(gomcp.TextContent).Text)
	}
}

func TestWorkerToolListPublishesSanitizedLeaseLoss(t *testing.T) {
	tool := NewWorkerTool()
	tool.entries = func() ([]runtimeregistry.Entry, error) {
		return []runtimeregistry.Entry{{WorkerID: "worker", LastLeaseLoss: &runtimeregistry.LeaseLossRecord{TaskID: "task", ExecutionID: "run", LeaseID: "fingerprint", LeaseGeneration: "7", Reason: "owner_mismatch", CleanupState: "confirmed"}}}, nil
	}
	req := gomcp.CallToolRequest{}
	req.Params.Name = "worker"
	req.Params.Arguments = map[string]any{"action": "list"}
	result, err := tool.Handle(context.Background(), req)
	if err != nil || result.IsError {
		t.Fatalf("worker list: %v %+v", err, result)
	}
	var payload struct {
		Workers []struct {
			Loss *runtimeregistry.LeaseLossRecord `json:"last_lease_loss"`
		} `json:"workers"`
	}
	raw := result.Content[0].(gomcp.TextContent).Text
	if err = json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Workers) != 1 || payload.Workers[0].Loss == nil || payload.Workers[0].Loss.TaskID != "task" || payload.Workers[0].Loss.Reason != "owner_mismatch" || payload.Workers[0].Loss.LeaseID != "fingerprint" {
		t.Fatalf("public MCP loss missing: %s", raw)
	}
}
