package weftlocal

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func importActiveTask(t *testing.T, status, releaseStatus string, allowCompletionEdges bool) (*Plugin, string, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ".weft")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Explicitly allow both completion edges so update and batch reach
	// the evidence guard after passing ordinary workflow validation.
	const workflow = `process: {name: historic-import}
initial: todo
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [todo, in_progress, completed]}
 - {from: in_progress, to: [todo, completed]}
preconditions:
 - {transition: {from: todo, to: claimed}, check: release_in_progress}
 - {transition: {from: claimed, to: in_progress}, check: release_in_progress}
`
	if err := os.WriteFile(filepath.Join(dir, "process.yaml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.New(filepath.Join(root, "imports.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	p := b4HandlerPlugin(t, store, WithProjectRoot(root))
	if allowCompletionEdges {
		definition, err := process.ParseAndValidate([]byte(workflow), "import completion")
		if err != nil {
			t.Fatal(err)
		}
		p.services.entity.Tasks = service.NewTaskService(service.DepsFromFullStore(store),
			service.WithStateMachine(process.NewStateMachine(definition)),
			service.WithWorkflowStateDefinitions(service.NewWorkflowProcessDefinitionLookup(store, root)))
	}
	env := syncinterchange.NewEnvelope()
	env.Projects = []syncinterchange.Project{{SourceID: "project", Name: "History"}}
	env.Releases = []syncinterchange.Release{{SourceID: "release", ProjectSourceID: "project", Name: "History", Status: releaseStatus}}
	env.Tasks = []syncinterchange.Task{{
		SourceID: "task", ProjectSourceID: "project", ReleaseSourceID: "release",
		Status: status, Title: "Imported task", AssignedTo: "owner",
	}}
	result, err := p.handleImportInterchange(t.Context(), importInterchangeParams{File: writeImportEnvelopeFileForTxnTest(t, env)})
	if err != nil {
		t.Fatal(err)
	}
	ids := unmarshalImportTxnResult(t, result).SourceToTarget
	row := b4HandlerGet(t, store, ids["task"])
	if string(row.Status) != status || row.ClaimedBy != "owner" {
		t.Fatalf("expected historical %s with saved owner, got %+v", status, row)
	}
	return p, ids["task"], ids["project"]
}

func TestInterchangeActiveRecordsHaveNoLifecycleHistory(t *testing.T) {
	for _, status := range []string{"claimed", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			p, id, _ := importActiveTask(t, status, "planned", false)
			rows, err := p.Store().ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: id})
			if err != nil || len(rows) != 0 {
				t.Fatalf("import must write no status history, including grandfather events: %+v, %v", rows, err)
			}
		})
	}
}

func TestInterchangeActiveRecordsRequireReleaseCheckOnEveryCompletionPath(t *testing.T) {
	for _, status := range []string{"claimed", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			for _, entry := range []string{"complete", "update", "batch", "force_update", "force_batch"} {
				t.Run(entry, func(t *testing.T) {
					p, id, project := importActiveTask(t, status, "in_progress", true)
					var args map[string]any
					switch entry {
					case "complete":
						args = map[string]any{"action": "complete", "task_id": id, "agent_id": "owner", "summary": "done"}
					case "update", "force_update":
						args = map[string]any{"action": "update", "task_id": id, "status": "completed", "force": entry == "force_update"}
					case "batch", "force_batch":
						args = map[string]any{"action": "batch", "filter": map[string]any{"project_id": project}, "update_fields": map[string]any{"status": "completed"}, "force": entry == "force_batch"}
					}
					_, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, args))
					var refusal *ProtocolError
					want := "task " + id + " must move to in_progress (or the workflow's work state) after claiming before completing"
					if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || refusal.Details["error_kind"] != "release_check_required" || refusal.Message != want {
						t.Fatalf("completion refusal = %v, want INVALID_PARAMS / release_check_required / %s", err, want)
					}
					row := b4HandlerGet(t, p.Store().(*sqlite.SQLiteStore), id)
					if string(row.Status) != status || row.CompletedAt != nil || row.ClaimedBy != "owner" {
						t.Fatalf("refused completion changed the historical record: %+v", row)
					}
				})
			}
		})
	}
}

func TestInterchangeActiveRecordsCompleteAfterClaimAndCheckedWork(t *testing.T) {
	for _, status := range []string{"claimed", "in_progress"} {
		t.Run(status, func(t *testing.T) {
			p, id, _ := importActiveTask(t, status, "planned", false)
			row := b4HandlerGet(t, p.Store().(*sqlite.SQLiteStore), id)
			liveCall(t, p, "releases", map[string]any{"action": "update", "release_id": row.ReleaseID, "status": "in_progress"})
			liveCall(t, p, "tasks", map[string]any{"action": "release", "task_id": id, "agent_id": "owner", "reason": "pick up imported work"})
			liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "owner"})
			enterPluginCheckedWork(t, p, id)
			liveCall(t, p, "tasks", map[string]any{"action": "complete", "task_id": id, "agent_id": "owner", "summary": "done"})
			row = b4HandlerGet(t, p.Store().(*sqlite.SQLiteStore), id)
			if row.Status != model.TaskStatusCompleted || row.CompletedAt == nil {
				t.Fatalf("task did not complete after checked work: %+v", row)
			}
		})
	}
}
