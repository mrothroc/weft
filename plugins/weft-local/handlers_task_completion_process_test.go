package weftlocal

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

func completionProcessYAML(name, targets string) string {
	if !strings.Contains(targets, "processing") {
		targets = "processing, " + targets
	}
	return fmt.Sprintf(`process: {name: %s, version: "1.0"}
states:
  - {name: todo, claimable: true, claim_target: claimed}
  - {name: claimed}
  - {name: processing, executor_action: implement}
  - {name: delivered, terminal: true, terminal_kind: success}
  - {name: archived, terminal: true, terminal_kind: success}
  - {name: aborted, terminal: true, terminal_kind: failure}
initial: todo
transitions:
  - {from: todo, to: [claimed, processing, delivered, archived, aborted]}
  - {from: claimed, to: [%s]}
  - {from: processing, to: [delivered]}
  - {from: delivered, to: [todo]}
gate_bindings: []
preconditions: []
gates: {}
`, name, targets)
}

func processCompletionFixture(t *testing.T, name, targets string) (*Plugin, *sqlite.SQLiteStore, *model.Task) {
	t.Helper()
	store := b4HandlerStore(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0755); err != nil {
		t.Fatal(err)
	}
	data := []byte(completionProcessYAML(name, targets))
	if _, err := process.ParseAndValidate(data, "completion test"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}
	p := b4HandlerPlugin(t, store, WithProjectRoot(root))
	project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "completion", ProcessName: name})
	if err != nil {
		t.Fatal(err)
	}
	task, err := p.services.entity.Tasks.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "completion body", Description: "preserve this"})
	if err != nil {
		t.Fatal(err)
	}
	// Claim through the plugin's real service and policy wiring.
	_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "claim", "task_id": task.ID, "agent_id": "owner"}))
	if err != nil {
		t.Fatal(err)
	}
	establishProcessCompletionEvidence(t, p, store, task.ID)
	task = b4HandlerGet(t, store, task.ID)
	return p, store, task
}

// Establish a real checked execution edge, then retain the claimed
// source snapshot used by the completion-selection fixtures.
func establishProcessCompletionEvidence(t *testing.T, p *Plugin, store storage.Store, id string) {
	t.Helper()
	if err := p.services.entity.Tasks.EnterWorkflowState(t.Context(), id, "owner", "claimed", "processing"); err != nil {
		t.Fatalf("enter checked custom work: %v", err)
	}
	db := store.(interface{ DB() *sql.DB }).DB()
	if _, err := db.Exec("UPDATE tasks SET status='claimed' WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
}

func completeProcessTask(t *testing.T, p *Plugin, id, actor string, target any, supplied bool) ([]byte, error) {
	t.Helper()
	args := map[string]any{"action": "complete", "task_id": id, "agent_id": actor, "summary": "completed work"}
	if supplied {
		args["target_status"] = target
	}
	return p.HandleRequest(t.Context(), "tasks", mustMarshal(t, args))
}

// completionSnapshot includes every observable completion side effect, not only
// the status. It catches retries that rewrite timestamps or increment counters.
type completionSnapshot struct {
	Task    *model.Task
	History []model.StatusTransition
	Work    []model.WorkLog
	Agent   *model.Agent
}

func snapshotCompletion(t *testing.T, store *sqlite.SQLiteStore, id string) completionSnapshot {
	t.Helper()
	history, err := store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	work, err := store.ListWorkLogs(t.Context(), storage.WorkLogFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.GetAgent(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	return completionSnapshot{b4HandlerGet(t, store, id), history, work, agent}
}

func TestTaskCompleteProcessSuccess(t *testing.T) {
	for _, source := range []string{"claimed", "processing"} {
		t.Run(source, func(t *testing.T) {
			p, store, task := processCompletionFixture(t, "delivery", "delivered, aborted")
			if source == "processing" {
				// The claim adapter does not enter custom work statuses. Seed this owned
				// lifecycle state only; completion still uses the full production handler.
				if _, err := store.DB().Exec("UPDATE tasks SET status=? WHERE id=?", source, task.ID); err != nil {
					t.Fatal(err)
				}
			}
			before := snapshotCompletion(t, store, task.ID)
			raw, err := completeProcessTask(t, p, task.ID, "owner", nil, false)
			if err != nil {
				t.Fatal(err)
			}
			if len(raw) == 0 {
				t.Fatal("missing plugin completion result")
			}
			after := snapshotCompletion(t, store, task.ID)
			if after.Task.Status != "delivered" || after.Task.ClaimedBy != "" || after.Task.ClaimedAt != nil || after.Task.CompletedAt == nil || after.Task.AssignedTo != task.AssignedTo || after.Task.Description != task.Description {
				t.Fatalf("completion = %+v, want delivered with cleared claim and preserved body/owner", after.Task)
			}
			if len(after.History) != len(before.History)+1 {
				t.Fatalf("history = %+v", after.History)
			}
			last := after.History[len(after.History)-1]
			if last.ToStatus != "delivered" || last.FromStatus != source || last.ChangedBy != "owner" || last.Reason != "completed work" {
				t.Fatalf("history = %+v", last)
			}
		})
	}
}

func TestTaskCompleteProcessSelection(t *testing.T) {
	for _, tc := range []struct {
		name, process, edges string
		target               any
		supplied             bool
		want, reason         string
	}{
		{name: "failure_only", edges: "aborted", reason: "no_legal_success_terminal"},
		{name: "no_direct_success", edges: "processing", reason: "no_legal_success_terminal"},
		{name: "ambiguous", edges: "delivered, archived, aborted", reason: "ambiguous_success_terminal"},
		{name: "ambiguous_reordered", edges: "archived, aborted, delivered", reason: "ambiguous_success_terminal"},
		{name: "select_delivered", edges: "delivered, archived", target: "delivered", supplied: true, want: "delivered"},
		{name: "select_archived", edges: "delivered, archived", target: "archived", supplied: true, want: "archived"},
		{name: "failure_target", edges: "delivered, aborted", target: "aborted", supplied: true, reason: "invalid_completion_target"},
		{name: "whitespace_target", edges: "delivered", target: " delivered ", supplied: true, reason: "invalid_completion_target"},
		{name: "unknown_target", edges: "delivered", target: "unknown", supplied: true, reason: "invalid_completion_target"},
		{name: "nonterminal_target", edges: "processing, delivered", target: "processing", supplied: true, reason: "invalid_completion_target"},
		{name: "unreachable_target", edges: "delivered", target: "archived", supplied: true, reason: "invalid_completion_target"},
		{name: "same_name_override", process: "software-engineering", edges: "aborted", reason: "no_legal_success_terminal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := tc.process
			if name == "" {
				name = "delivery"
			}
			p, store, task := processCompletionFixture(t, name, tc.edges)
			before := snapshotCompletion(t, store, task.ID)
			_, err := completeProcessTask(t, p, task.ID, "owner", tc.target, tc.supplied)
			after := snapshotCompletion(t, store, task.ID)
			if tc.want != "" {
				if err != nil || string(after.Task.Status) != tc.want {
					t.Fatalf("Complete = %v, task %+v", err, after.Task)
				}
				return
			}
			var pe *ProtocolError
			if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.Details["reason"] != tc.reason || pe.Details["process_name"] != name || !strings.Contains(pe.Message, "claimed") || !strings.Contains(pe.Message, name) {
				t.Fatalf("refusal = %+v", err)
			}
			if tc.reason == "ambiguous_success_terminal" && !reflect.DeepEqual(pe.Details["candidates"], []string{"archived", "delivered"}) {
				t.Fatalf("candidates = %v", pe.Details)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("refusal changed state: before %+v after %+v", before, after)
			}
		})
	}
}

func TestTaskCompleteProcessRetry(t *testing.T) {
	p, store, task := processCompletionFixture(t, "delivery", "delivered, archived")
	if _, err := completeProcessTask(t, p, task.ID, "owner", "delivered", true); err != nil {
		t.Fatal(err)
	}
	before := snapshotCompletion(t, store, task.ID)
	for _, target := range []*string{nil, stringPointer("delivered")} {
		args := map[string]any{"action": "complete", "task_id": task.ID, "agent_id": "owner", "summary": "retry must preserve original summary"}
		if target != nil {
			args["target_status"] = *target
		}
		_, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, args))
		if err != nil {
			t.Fatal(err)
		}
		if after := snapshotCompletion(t, store, task.ID); !reflect.DeepEqual(before, after) {
			t.Fatal("retry duplicated effects")
		}
	}
	for _, tc := range []struct{ actor, target, code, reason string }{
		{"owner", "archived", "INVALID_PARAMS", "terminal_target_conflict"},
		{"stranger", "delivered", "FORBIDDEN", ""},
	} {
		_, err := completeProcessTask(t, p, task.ID, tc.actor, tc.target, true)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != tc.code || tc.reason != "" && pe.Details["reason"] != tc.reason {
			t.Fatalf("retry refusal=%v", err)
		}
		if after := snapshotCompletion(t, store, task.ID); !reflect.DeepEqual(before, after) {
			t.Fatal("refused retry mutated state")
		}
	}
	if _, err := store.DB().Exec("DELETE FROM task_status_log WHERE task_id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := completeProcessTask(t, p, task.ID, "owner", "delivered", true); err == nil {
		t.Fatal("retry without receipt succeeded")
	}
}

func stringPointer(s string) *string { return &s }

func TestTaskCompleteProcessTargetInput(t *testing.T) {
	p, store, task := processCompletionFixture(t, "delivery", "delivered")
	for _, target := range []any{"", " \t", 23} {
		before := snapshotCompletion(t, store, task.ID)
		_, err := completeProcessTask(t, p, task.ID, "owner", target, true)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || !strings.Contains(pe.Message, "target_status must be") {
			t.Fatalf("target %v refusal=%v", target, err)
		}
		if !reflect.DeepEqual(before, snapshotCompletion(t, store, task.ID)) {
			t.Fatal("invalid target mutated task")
		}
	}
	_, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "get", "task_id": task.ID, "target_status": "delivered"}))
	if err == nil {
		t.Fatal("get accepted completion-only parameter")
	}
}

func TestTaskCompleteFailureTerminalConflict(t *testing.T) {
	p, store, task := processCompletionFixture(t, "delivery", "aborted")
	if _, err := store.DB().Exec("UPDATE tasks SET status='aborted' WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"delivered", "aborted"} {
		before := snapshotCompletion(t, store, task.ID)
		_, err := completeProcessTask(t, p, task.ID, "owner", target, true)
		var pe *ProtocolError
		want := "terminal_target_conflict"
		if target == "aborted" {
			want = "no_legal_success_terminal"
		}
		if !errors.As(err, &pe) || pe.Details["reason"] != want {
			t.Fatalf("failure terminal=%v", err)
		}
		if !reflect.DeepEqual(before, snapshotCompletion(t, store, task.ID)) {
			t.Fatal("failure terminal mutated")
		}
	}
}

func TestTaskCompleteReturnedModelOnRetry(t *testing.T) {
	p, _, task := processCompletionFixture(t, "delivery", "delivered")
	for i := 0; i < 2; i++ {
		raw, err := completeProcessTask(t, p, task.ID, "owner", nil, false)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Data struct {
				Task model.Task `json:"task"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		// Raw responses have a serving envelope; retain body evidence irrespective
		// of the transport wrapper used by the plugin entry point.
		if !strings.Contains(string(raw), "preserve this") {
			t.Fatalf("full model missing: %s", raw)
		}
	}
}

func TestTaskCompleteProcessAtomicAudit(t *testing.T) {
	p, store, task := processCompletionFixture(t, "delivery", "delivered")
	before := snapshotCompletion(t, store, task.ID)
	if _, err := store.DB().Exec(`CREATE TRIGGER reject_completion_history BEFORE INSERT ON task_status_log BEGIN SELECT RAISE(ABORT,'completion history unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := completeProcessTask(t, p, task.ID, "owner", nil, false); err == nil {
		t.Fatal("history failure accepted")
	}
	if !reflect.DeepEqual(before, snapshotCompletion(t, store, task.ID)) {
		t.Fatal("audit failure partially applied completion")
	}
}

func TestTaskCompleteSDLCShape(t *testing.T) {
	for _, kind := range []string{"stock", "stage_copy", "repository_copy"} {
		for _, source := range []string{"claimed", "in_progress"} {
			t.Run(kind+"_"+source, func(t *testing.T) {
				store := b4HandlerStore(t)
				root := t.TempDir()
				data := sdlccontract.MustRead("software-engineering")
				if kind == "stage_copy" {
					data = []byte(strings.Replace(string(data), "name: software-engineering", "name: stage-copy", 1))
					data = []byte(strings.Replace(string(data), "  - name: in_progress\n", "  - name: in_progress\n    execution: {engine: codex, model: test-model, options: {reasoning_effort: high}}\n", 1))
				}
				if kind == "repository_copy" {
					var err error
					data, err = os.ReadFile("../../.weft/process.yaml")
					if err != nil {
						t.Fatal(err)
					}
				}
				def, err := process.ParseAndValidate(data, "SDLC copy")
				if err != nil {
					t.Fatal(err)
				}
				if process.NewStateMachine(def).IsLegalTransition(source, "completed") {
					t.Fatal("fixture hides operation allowance with direct edge")
				}
				if kind != "stock" {
					var body map[string]any
					if err := yaml.Unmarshal(data, &body); err != nil {
						t.Fatal(err)
					}
					gates := body["gates"].(map[string]any)
					for name := range gates {
						gates[name] = map[string]any{}
					}
					data, err = yaml.Marshal(body)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Join(root, ".weft"), 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(root, ".weft/process.yaml"), data, 0600); err != nil {
						t.Fatal(err)
					}
				}
				p := b4HandlerPlugin(t, store, WithProjectRoot(root))
				project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "SDLC"})
				if err != nil {
					t.Fatal(err)
				}
				task, err := p.services.entity.Tasks.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "SDLC completion"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "claim", "task_id": task.ID, "agent_id": "owner"})); err != nil {
					t.Fatal(err)
				}
				if source == "claimed" {
					_, err := completeProcessTask(t, p, task.ID, "owner", nil, false)
					var refusal *ProtocolError
					if !errors.As(err, &refusal) || refusal.Details["error_kind"] != "release_check_required" {
						t.Fatalf("unchecked completion from claimed: %v", err)
					}
				}
				enterPluginCheckedWork(t, p, task.ID)
				if _, err := completeProcessTask(t, p, task.ID, "owner", nil, false); err != nil {
					t.Fatalf("SDLC allowance lost: %v", err)
				}
				if got := b4HandlerGet(t, store, task.ID); got.Status != "completed" {
					t.Fatalf("status=%q want completed", got.Status)
				}
			})
		}
	}
}

func TestTaskCompleteCustomEntryAdvice(t *testing.T) {
	_, store, task := processCompletionFixture(t, "delivery", "delivered")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0755); err != nil {
		t.Fatal(err)
	}
	data := `process: {name: processing-only}
initial: queued
states:
 - {name: queued, claimable: true, claim_target: processing}
 - {name: processing, executor_action: implement}
 - {name: parked}
 - {name: shipped, terminal: true, terminal_kind: success}
transitions:
 - {from: queued, to: [processing, parked]}
 - {from: processing, to: [shipped]}
`
	if err := os.WriteFile(filepath.Join(root, ".weft/process.yaml"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	p := b4HandlerPlugin(t, store, WithProjectRoot(root))
	for _, source := range []string{"parked", "queued"} {
		if _, err := store.DB().Exec("UPDATE tasks SET status=? WHERE id=?", source, task.ID); err != nil {
			t.Fatal(err)
		}
		before := snapshotCompletion(t, store, task.ID)
		_, err := completeProcessTask(t, p, task.ID, "owner", nil, false)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Details["reason"] != "invalid_completion_source" || !reflect.DeepEqual(pe.Details["legal_entry_states"], []string{"processing"}) || !strings.Contains(pe.Message, "processing") || strings.Contains(pe.Message, `requires "claimed"`) {
			t.Fatalf("process entry advice=%v", err)
		}
		if source == "queued" && !strings.Contains(pe.Message, "claim") {
			t.Fatalf("missing claim-first advice: %v", err)
		}
		if !reflect.DeepEqual(before, snapshotCompletion(t, store, task.ID)) {
			t.Fatal("entry refusal mutated task")
		}
	}
}

func TestTaskCompleteProcessWorkflowReload(t *testing.T) {
	p, store, first := processCompletionFixture(t, "delivery", "delivered")
	tier1 := filepath.Join(p.projectRoot, ".weft/process.yaml")
	tier2 := filepath.Join(p.projectRoot, ".weft/workflows/default.yaml")
	if err := os.MkdirAll(filepath.Dir(tier2), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tier2, []byte(completionProcessYAML("tier-two", "archived")), 0600); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"delivered", "archived", "delivered"} {
		task := first
		if i > 0 {
			var err error
			task, err = p.services.entity.Tasks.Create(t.Context(), model.CreateTask{ProjectID: first.ProjectID, Title: "next completion"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = p.services.entity.Tasks.Claim(t.Context(), task.ID, "owner"); err != nil {
				t.Fatal(err)
			}
		}
		if i == 1 {
			if err := os.Remove(tier1); err != nil {
				t.Fatal(err)
			}
		}
		if i == 2 {
			if err := os.WriteFile(tier2, []byte(completionProcessYAML("tier-two", "delivered")), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if i > 0 {
			establishProcessCompletionEvidence(t, p, store, task.ID)
		}
		if _, err := completeProcessTask(t, p, task.ID, "owner", nil, false); err != nil {
			t.Fatal(err)
		}
		if got := b4HandlerGet(t, store, task.ID); string(got.Status) != want {
			t.Fatalf("call %d target=%s want %s", i, got.Status, want)
		}
	}
}

func TestTaskCompleteProcessOwnership(t *testing.T) {
	for _, actor := range []string{"stranger", "coordinator", ""} {
		p, store, task := processCompletionFixture(t, "delivery", "delivered")
		before := snapshotCompletion(t, store, task.ID)
		_, err := completeProcessTask(t, p, task.ID, actor, nil, false)
		var pe *ProtocolError
		if !errors.As(err, &pe) || (pe.Code != "FORBIDDEN" && pe.Code != "INVALID_PARAMS") {
			t.Fatalf("actor %q completion=%v", actor, err)
		}
		if !reflect.DeepEqual(before, snapshotCompletion(t, store, task.ID)) {
			t.Fatal("unauthorized completion mutated state")
		}
	}
}

func TestTaskCompleteProcessNullTarget(t *testing.T) {
	p, store, task := processCompletionFixture(t, "delivery", "delivered")
	if _, err := completeProcessTask(t, p, task.ID, "owner", nil, true); err != nil {
		t.Fatal(err)
	}
	if got := b4HandlerGet(t, store, task.ID); got.Status != "delivered" {
		t.Fatalf("null target=%s want delivered", got.Status)
	}
}

func TestTaskCompleteProcessUnclaimed(t *testing.T) {
	p, store, task := processCompletionFixture(t, "delivery", "delivered")
	if _, err := store.DB().Exec("UPDATE tasks SET status='processing',claimed_by='',claimed_at=NULL WHERE id=?", task.ID); err != nil {
		t.Fatal(err)
	}
	before := snapshotCompletion(t, store, task.ID)
	if _, err := p.services.entity.Tasks.Complete(t.Context(), task.ID, "", "unclaimed"); !errors.Is(err, model.ErrForbidden) {
		t.Fatalf("unclaimed processing=%v want forbidden", err)
	}
	if !reflect.DeepEqual(before, snapshotCompletion(t, store, task.ID)) {
		t.Fatal("unclaimed completion changed state")
	}
}

func TestTaskCompleteShapeCustomWork(t *testing.T) {
	for _, variant := range []string{"missing_work", "projected_work", "failure_completed"} {
		t.Run(variant, func(t *testing.T) {
			p, store, task := processCompletionFixture(t, "delivery", "delivered")
			kind := "success"
			if variant == "failure_completed" {
				kind = "failure"
			}
			extra := "  - {name: completed, terminal: true, terminal_kind: " + kind + "}\n"
			targets := "completed"
			if variant != "missing_work" {
				projection := ""
				if variant == "projected_work" {
					projection = ", status_projection: claimed"
				}
				state := "in_progress"
				if variant == "projected_work" {
					state = "alternate_work"
				}
				extra += "  - {name: " + state + projection + "}\n"
				targets += ", " + state
			}
			data := strings.Replace(completionProcessYAML("delivery", "delivered"), "initial: todo", extra+"initial: todo", 1)
			data = strings.Replace(data, "[claimed, processing, delivered, archived, aborted]", "[claimed, processing, delivered, archived, aborted, "+targets+"]", 1)
			if err := os.WriteFile(filepath.Join(p.projectRoot, ".weft/process.yaml"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := store.DB().Exec("UPDATE tasks SET status='processing' WHERE id=?", task.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := completeProcessTask(t, p, task.ID, "owner", nil, false); err != nil {
				t.Fatalf("custom work misclassified as SDLC: %v", err)
			}
			if got := b4HandlerGet(t, store, task.ID); got.Status != "delivered" {
				t.Fatalf("status=%s want delivered", got.Status)
			}
		})
	}
}
