package weftlocal

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestReleaseClaimAdmission(t *testing.T) {
	for _, status := range []model.TaskStatus{model.TaskStatusTodo, model.TaskStatusNeedsDesign, model.TaskStatusReadyForImplementation} {
		t.Run(string(status), func(t *testing.T) {
			p := testPlugin(t)
			ctx := t.Context()
			project, err := p.Store().CreateProject(ctx, model.CreateProject{Name: "Project"})
			if err != nil {
				t.Fatal(err)
			}
			release, err := p.Store().CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "Release"})
			if err != nil {
				t.Fatal(err)
			}
			task, err := p.Store().CreateTask(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "Task", Status: string(status)})
			if err != nil {
				t.Fatal(err)
			}
			args := mustMarshal(t, map[string]any{"action": "claim", "task_id": task.ID, "agent_id": "owner"})
			_, err = p.HandleRequest(ctx, "tasks", args)
			var refusal *ProtocolError
			want := "release " + release.ID + " is still in \"planned\"; pass plan_review and flip to in_progress before starting implementation work: invalid"
			if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" ||
				refusal.Details["error_kind"] != "release_not_in_progress" || refusal.Message != want {
				t.Fatalf("planned release diagnostic = %v", err)
			}
			current, err := p.Store().GetTask(ctx, task.ID)
			if err != nil || current.Status != status || current.ClaimedBy != "" {
				t.Fatalf("refused claim changed task: %+v, %v", current, err)
			}
			liveCall(t, p, "releases", map[string]any{"action": "update", "release_id": release.ID, "status": "in_progress"})
			if _, err := p.HandleRequest(ctx, "tasks", args); err != nil {
				t.Fatalf("claim on active release: %v", err)
			}
		})
	}
}

func TestCompletionRequiresPostClaimReleaseCheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		linked bool
	}{
		{"without_release", false},
		{"with_release", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testPlugin(t)
			ctx := t.Context()
			project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Project"}))
			create := map[string]any{"action": "create", "project_id": project, "name": "Task"}
			var release string
			if tc.linked {
				release = liveID(t, liveCall(t, p, "releases", map[string]any{"action": "create", "project_id": project, "name": "Release"}))
				create["release_id"] = release
			}
			id := liveID(t, liveCall(t, p, "tasks", create))
			if tc.linked {
				liveCall(t, p, "releases", map[string]any{"action": "update", "release_id": release, "status": "in_progress"})
			}
			liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "owner"})
			complete := mustMarshal(t, map[string]any{"action": "complete", "task_id": id, "agent_id": "owner", "summary": "done"})
			_, err := p.HandleRequest(ctx, "tasks", complete)
			var refusal *ProtocolError
			want := "task " + id + " must move to in_progress (or the workflow's work state) after claiming before completing"
			if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" ||
				refusal.Details["error_kind"] != "release_check_required" || refusal.Message != want {
				t.Fatalf("completion without checked transition = %v, want %q with error_kind release_check_required", err, want)
			}
			current, err := p.Store().GetTask(ctx, id)
			if err != nil || current.Status != model.TaskStatusClaimed || current.CompletedAt != nil || current.ReleaseID != release {
				t.Fatalf("refused completion changed task: %+v, %v", current, err)
			}
			liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": id, "status": "in_progress"})
			if _, err := p.HandleRequest(ctx, "tasks", complete); err != nil {
				t.Fatalf("completion after work: %v", err)
			}
		})
	}
}

func TestHistoricalCompletionInsertIsPrivate(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Project"}))
	params := model.CreateTask{ProjectID: project, Title: "Task", Status: "completed"}
	t.Run("service", func(t *testing.T) {
		if _, err := p.services.entity.Tasks.Create(ctx, params); !errors.Is(err, model.ErrInvalid) ||
			!strings.Contains(err.Error(), "historical import") {
			t.Fatalf("ordinary create-as-completed error = %v", err)
		}
	})
	t.Run("storage", func(t *testing.T) {
		if _, err := p.Store().CreateTask(ctx, params); !errors.Is(err, model.ErrInvalid) ||
			!strings.Contains(err.Error(), "historical import") {
			t.Fatalf("raw create-as-completed error = %v", err)
		}
	})
	t.Run("tool", func(t *testing.T) {
		id := liveID(t, liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": project, "name": "Task"}))
		for _, action := range []string{"create", "update"} {
			args := map[string]any{"action": action, "status": "completed", "imported_completion": true}
			if action == "create" {
				args["project_id"], args["name"] = project, "Crafted insert"
			} else {
				args["task_id"] = id
			}
			_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, args))
			var refusal *ProtocolError
			if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || !strings.Contains(refusal.Message, "imported_completion") {
				t.Fatalf("crafted %s error = %v", action, err)
			}
		}
	})
}

func TestReleaseAdmissionAtStorageAndBatch(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Project"}))
	active := liveID(t, liveCall(t, p, "releases", map[string]any{"action": "create", "project_id": project, "name": "Active"}))
	planned := liveID(t, liveCall(t, p, "releases", map[string]any{"action": "create", "project_id": project, "name": "Planned"}))
	liveCall(t, p, "releases", map[string]any{"action": "update", "release_id": active, "status": "in_progress"})
	t.Run("raw_claim", func(t *testing.T) {
		task := liveID(t, liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": project, "release_id": planned, "name": "Task"}))
		current, err := p.Store().GetTask(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Store().ClaimTaskLifecycle(ctx, task, "owner", &current.UpdatedAt)
		if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "release "+planned+" is still in") {
			t.Fatalf("raw claim = %v", err)
		}
	})
	t.Run("batch_effective_release", func(t *testing.T) {
		id := liveID(t, liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": project, "release_id": active, "name": "Task", "release_addition_approved_by": "fixture operator", "release_addition_reason": "exercise batch work entry"}))
		liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "owner"})
		_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{
			"action": "batch", "filter": map[string]any{"project_id": project, "status": "claimed"},
			"update_fields": map[string]any{"status": "in_progress", "release_id": planned}, "force": true,
		}))
		var refusal *ProtocolError
		if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || !strings.Contains(refusal.Message, "release "+planned+" is still in") {
			t.Fatalf("batch work entry against destination release = %v", err)
		}
		current, err := p.Store().GetTask(ctx, id)
		if err != nil || current.Status != model.TaskStatusClaimed || current.ReleaseID != active {
			t.Fatalf("refused batch changed task: %+v %v", current, err)
		}
	})
}

func TestReleaseClaimWaiverIsAuditedOnce(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Project"}))
	release := liveID(t, liveCall(t, p, "releases", map[string]any{"action": "create", "project_id": project, "name": "Planned"}))
	id := liveID(t, liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": project, "release_id": release, "name": "Task"}))
	for _, action := range []string{"claim", "update"} {
		for _, field := range []string{"claim_waiver_approved_by", "claim_waiver_reason"} {
			args := map[string]any{"action": action, "task_id": id, "agent_id": "owner", field: "alone"}
			if action == "update" {
				args["status"] = "in_progress"
			}
			_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, args))
			var refusal *ProtocolError
			const message = "claim_waiver_approved_by and claim_waiver_reason are both required together for a release claim waiver"
			if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" ||
				refusal.Details["error_kind"] != "incomplete_claim_waiver" || refusal.Message != message {
				t.Fatalf("%s %s: %v", action, field, err)
			}
		}
	}
	liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": id, "agent_id": "owner", "claim_waiver_approved_by": "operator", "claim_waiver_reason": "first action"})
	work := map[string]any{"action": "update", "task_id": id, "status": "in_progress"}
	_, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, work))
	if err == nil || !strings.Contains(err.Error(), "is still in \"planned\"") {
		t.Fatalf("claim waiver survived into next action: %v", err)
	}
	work["claim_waiver_approved_by"], work["claim_waiver_reason"] = "operator", "second action"
	liveCall(t, p, "tasks", work)
	history := liveCall(t, p, "tasks", map[string]any{"action": "list_status_history", "task_id": id})
	for _, want := range []string{`"claim_waiver"`, `"approved_by":"operator"`, `"reason":"first action"`, `"reason":"second action"`} {
		if !strings.Contains(string(history), want) {
			t.Fatalf("audit lacks %s: %s", want, history)
		}
	}
	liveCall(t, p, "tasks", map[string]any{"action": "complete", "task_id": id, "agent_id": "owner", "summary": "done"})
}

func TestReleaseAndAuthorshipWaiversShareAnAtomicAudit(t *testing.T) {
	p := testPlugin(t)
	ctx := t.Context()
	project := liveID(t, liveCall(t, p, "projects", map[string]any{"action": "create", "name": "Project"}))
	release := liveID(t, liveCall(t, p, "releases", map[string]any{"action": "create", "project_id": project, "name": "Release"}))
	id := liveID(t, liveCall(t, p, "tasks", map[string]any{"action": "create", "project_id": project, "release_id": release, "name": "Task"}))
	design, err := p.Store().CreateDesign(ctx, model.CreateDesign{TaskID: id, Content: "approved design", Author: "original"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.services.workflow.DesignAttestations.ApproveByOperator(ctx, design.ID, "design operator", "review unavailable"); err != nil {
		t.Fatal(err)
	}
	args := mustMarshal(t, map[string]any{
		"action": "claim", "task_id": id, "agent_id": "replacement",
		"claim_waiver_approved_by": "release operator", "claim_waiver_reason": "exception",
		"design_cleared_by": "design operator", "design_cleared_reason": "handoff",
	})
	db := p.Store().(*sqlite.SQLiteStore).DB()
	if _, err := db.Exec(`CREATE TRIGGER deny_claim_audit BEFORE INSERT ON task_status_log
		WHEN NEW.lifecycle_seq IS NOT NULL BEGIN SELECT RAISE(ABORT,'approval record unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleRequest(ctx, "tasks", args); err == nil {
		t.Fatal("claim survived rejected audit")
	}
	row, err := p.Store().GetTask(ctx, id)
	if err != nil || row.Status != model.TaskStatusTodo || row.ClaimedBy != "" {
		t.Fatalf("failed audit left a claim: %+v, %v", row, err)
	}
	if _, err := db.Exec("DROP TRIGGER deny_claim_audit"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleRequest(ctx, "tasks", args); err != nil {
		t.Fatal(err)
	}
	entries, err := p.Store().ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: id})
	if err != nil || len(entries) != 1 || entries[0].ActionAudit == nil {
		t.Fatalf("claim history: %+v, %v", entries, err)
	}
	approval := entries[0].ActionAudit.Approvals["claim_waiver"]
	if approval.ApprovedBy != "release operator" || approval.Reason != "exception" ||
		!strings.Contains(entries[0].Reason, "design operator: handoff") || entries[0].ChangedBy != "replacement" {
		t.Fatalf("independent approvals not recorded: entry=%+v approval=%+v", entries[0], approval)
	}
}

func TestGrandfatheredCustomInitialTaskCannotCompleteWithoutClaim(t *testing.T) {
	root := t.TempDir()
	workflowDir := filepath.Join(root, ".weft")
	if err := os.Mkdir(workflowDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const workflow = `process: {name: custom-initial}
initial: queued
states:
 - {name: queued, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: completed, terminal: true, terminal_kind: success}
transitions:
 - {from: queued, to: [claimed, completed]}
 - {from: claimed, to: [completed]}
`
	if err := os.WriteFile(filepath.Join(workflowDir, "process.yaml"), []byte(workflow), 0o600); err != nil {
		t.Fatal(err)
	}

	historical, err := os.ReadFile("internal/storage/sqlite/testdata/schema_v70.sql")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "upgrade.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	const stamp = "2026-01-01T00:00:00.000000000Z"
	if _, err := db.Exec(string(historical)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"complete", "update", "force_update", "batch", "force_batch"} {
		if _, err := db.Exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES(?,?,?,?)`, id, id, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO tasks(id,project_id,title,status,created_at,updated_at)
			VALUES (?,?,'Task','queued',?,?)`, id, id, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storeinit.OpenSQLite(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	p := b4HandlerPlugin(t, store, WithProjectRoot(root))
	cases := []struct {
		id   string
		args map[string]any
	}{
		{"complete", map[string]any{"action": "complete", "task_id": "complete", "agent_id": "owner", "summary": "done"}},
		{"update", map[string]any{"action": "update", "task_id": "update", "status": "completed"}},
		{"force_update", map[string]any{"action": "update", "task_id": "force_update", "status": "completed", "force": true}},
		{"batch", map[string]any{"action": "batch", "filter": map[string]any{"project_id": "batch"}, "update_fields": map[string]any{"status": "completed"}}},
		{"force_batch", map[string]any{"action": "batch", "filter": map[string]any{"project_id": "force_batch"}, "update_fields": map[string]any{"status": "completed"}, "force": true}},
	}
	for _, tc := range cases {
		t.Run(tc.id, func(t *testing.T) {
			var event, owner string
			err := store.(*sqlite.SQLiteStore).DB().QueryRow(
				`SELECT json_extract(action_audit, '$.event'), claimed_by
				 FROM task_status_log JOIN tasks ON tasks.id=task_status_log.task_id WHERE tasks.id=?`, tc.id).Scan(&event, &owner)
			if err != nil || event != "grandfather" || owner != "" {
				t.Fatalf("custom initial fixture must be grandfathered and never claimed: event=%q owner=%q err=%v", event, owner, err)
			}
			reply, refusal := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, tc.args))
			row, err := store.GetTask(t.Context(), tc.id)
			if err != nil {
				t.Fatal(err)
			}
			if refusal == nil || row.Status != "queued" || row.ClaimedBy != "" || row.CompletedAt != nil {
				t.Fatalf("never-claimed grandfathered task must stay queued: status=%q completed=%v reply=%s error=%v", row.Status, row.CompletedAt, reply, refusal)
			}
			t.Logf("completion refused: %v", refusal)
		})
	}
}

func enterPluginCheckedWork(t *testing.T, p *Plugin, id string) {
	t.Helper()
	liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": id, "status": "in_progress"})
}
