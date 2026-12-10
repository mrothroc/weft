package weftlocal

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestTaskCompletionAuditAtomicity(t *testing.T) {
	for _, failHistory := range []bool{false, true} {
		name := "healthy"
		if failHistory {
			name = "history_insert_fails"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			store, err := sqlite.New(filepath.Join(root, "audit.db"), root, false)
			if err != nil {
				t.Fatal(err)
			}
			p, err := New("", WithStore(store))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Close() })
			project, err := store.CreateProject(ctx, model.CreateProject{Name: "audit atomicity"})
			if err != nil {
				t.Fatal(err)
			}
			task, err := p.services.entity.Tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "completion audit"})
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.services.entity.Tasks.Claim(ctx, task.ID, "audit-agent")
			if err != nil {
				t.Fatal(err)
			}
			enterPluginCheckedWork(t, p, task.ID)
			before, err := store.GetTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if failHistory {
				_, err = store.DB().ExecContext(ctx, `CREATE TRIGGER fail_completion_history BEFORE INSERT ON task_status_log
					WHEN NEW.to_status = 'completed' BEGIN SELECT RAISE(FAIL, 'injected completion history failure'); END`)
				if err != nil {
					t.Fatal(err)
				}
			}
			const summary = "audit summary: durable evidence, including UTF-8 ✓"
			request, err := json.Marshal(map[string]string{"action": "complete", "task_id": task.ID, "agent_id": "audit-agent", "summary": summary})
			if err != nil {
				t.Fatal(err)
			}
			raw, callErr := p.HandleRequest(ctx, "tasks", request)
			after, err := store.GetTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			history, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
			if err != nil {
				t.Fatal(err)
			}
			var completion []model.StatusTransition
			for _, row := range history {
				if row.ToStatus == "completed" {
					completion = append(completion, row)
				}
			}
			readBytes := 0
			if len(completion) == 1 {
				readBytes = len(completion[0].Reason)
			}
			t.Logf("call_error=%v response=%s", callErr, raw)
			t.Logf("before=%s after=%s completed_at_set=%t completion_history_rows=%d sent_bytes=%d read_bytes=%d echoed_summary=%t", before.Status, after.Status, after.CompletedAt != nil, len(completion), len(summary), readBytes, bytes.Contains(raw, []byte(summary)))
			if failHistory {
				// The registered tool sanitizes internal errors and marshals a nil
				// result as null. It must not return a completed-task receipt.
				if callErr == nil || (len(raw) != 0 && !bytes.Equal(raw, []byte("null"))) {
					t.Errorf("failed history write acknowledged completion: error=%v response=%s", callErr, raw)
				}
				if after.Status != before.Status || after.CompletedAt != nil || after.ClaimedBy != before.ClaimedBy || !after.UpdatedAt.Equal(before.UpdatedAt) || len(completion) != 0 {
					t.Errorf("audit failure did not roll back lifecycle: before=%+v after=%+v history=%+v", before, after, completion)
				}
				return
			}
			if callErr != nil || after.Status != model.TaskStatusCompleted || after.CompletedAt == nil || !bytes.Contains(raw, []byte(summary)) || after.AssignedTo != before.AssignedTo || after.ClaimedBy != "" || after.ClaimedAt != nil {
				t.Fatalf("healthy completion did not preserve lifecycle/summary contract: %v", callErr)
			}
			if len(completion) != 1 || completion[0].Reason != summary || completion[0].ChangedBy != "audit-agent" || readBytes == 0 {
				t.Fatalf("completion history missing exact nonempty summary/actor: %+v", completion)
			}
		})
	}
}

func TestTaskCompletionAuditLazyStore(t *testing.T) {
	ctx := context.Background()
	root, path := initializedLazyStoreProject(t)
	p, err := New(path, WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	project, err := p.Store().CreateProject(ctx, model.CreateProject{Name: "shipped lazy store"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := p.services.entity.Tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "lazy audit"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.services.entity.Tasks.Claim(ctx, task.ID, "actor"); err != nil {
		t.Fatal(err)
	}
	enterPluginCheckedWork(t, p, task.ID)
	const summary = "lazy SQLite completion summary"
	request := mustMarshal(t, map[string]string{"action": "complete", "task_id": task.ID, "agent_id": "actor", "summary": summary})
	if _, err := p.HandleRequest(ctx, "tasks", request); err != nil {
		t.Fatal(err)
	}
	rows, err := p.Store().ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	var count int
	for _, row := range rows {
		if row.ToStatus == "completed" {
			count++
			if row.Reason != summary || row.ChangedBy != "actor" {
				t.Fatalf("lazy store lost audit metadata: %+v", row)
			}
			t.Logf("lazy store sent_bytes=%d read_bytes=%d", len(summary), len(row.Reason))
		}
	}
	if count != 1 {
		t.Fatalf("lazy store completion history rows=%d, want 1", count)
	}
}
