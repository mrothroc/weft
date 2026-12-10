package daemoncontract_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
	"wefthq.dev/weft/sdlc-contract/workflowstate"
)

func observeCompletion(t *testing.T, s workflowstate.Scenario) workflowstate.Observation {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	store, tasks := seedCompletionWork(t, root, s)
	if s.Definition.Inline != nil || s.Definition.ProjectCopy != nil {
		data := workflowDefinitionYAML(t, s.Definition)
		if err := os.WriteFile(filepath.Join(root, ".weft/process.yaml"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	lookup := service.NewWorkflowProcessDefinitionLookup(store, root)
	next := 0
	newTask := func() *model.Task {
		t.Helper()
		task := tasks[next]
		next++
		return task
	}
	task := newTask()
	def, err := lookup.CompletionDefinitionForTask(t.Context(), task)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func() (*model.Task, int, int, int) {
		row, err := store.GetTask(t.Context(), task.ID)
		if err != nil {
			t.Fatal(err)
		}
		history, err := store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		work, err := store.ListWorkLogs(t.Context(), storage.WorkLogFilter{TaskID: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		agent, err := store.GetAgent(t.Context(), "owner")
		if err != nil {
			t.Fatal(err)
		}
		return row, len(history), len(work), agent.TasksCompleted
	}
	var observed workflowstate.Observation
	for _, op := range s.Operations {
		if op.FreshTask {
			task = newTask()
		}
		before, h, w, c := snapshot()
		actor := op.Actor
		if actor == "" {
			actor = "owner"
		}
		args := map[string]any{"action": "complete", "task_id": task.ID, "agent_id": actor, "summary": "conformance completion"}
		if op.TargetStatus != nil {
			args["target_status"] = *op.TargetStatus
		}
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		_, operationErr := p.HandleRequest(t.Context(), "tasks", raw)
		after, hh, ww, cc := snapshot()
		effects := &workflowstate.CompletionEffects{HistoryDelta: hh - h, WorkDelta: ww - w, CounterDelta: cc - c, Completed: after.CompletedAt != nil, Unchanged: reflect.DeepEqual(before, after)}
		result := workflowstate.Result{Status: string(after.Status), RecordedState: string(after.Status), Owner: after.ClaimedBy, ProcessName: def.Name, Completion: effects}
		if operationErr != nil {
			var pe *weftlocal.ProtocolError
			if !errors.As(operationErr, &pe) {
				t.Fatalf("completion error: %v", operationErr)
			}
			result.Code, result.Message = pe.Code, pe.Message
			result.ErrorKind, _ = pe.Details["error_kind"].(string)
			result.Reason, _ = pe.Details["reason"].(string)
			result.ProcessName, _ = pe.Details["process_name"].(string)
			effects.Candidates, _ = pe.Details["candidates"].([]string)
			effects.LegalEntryStates, _ = pe.Details["legal_entry_states"].([]string)
		}
		if operationErr == nil && after.Description != before.Description {
			t.Fatal("completion lost body metadata")
		}
		observed.Steps = append(observed.Steps, result)
	}
	if raw, err := json.Marshal(struct {
		Scenario    workflowstate.Scenario
		Observation workflowstate.Observation
	}{s, observed}); err == nil {
		t.Logf("completion-corpus: %s", raw)
	}
	return observed
}

func seedCompletionWork(t *testing.T, root string, s workflowstate.Scenario) (*sqlite.SQLiteStore, []*model.Task) {
	t.Helper()
	ctx := t.Context()
	count := 1
	for _, op := range s.Operations {
		if op.FreshTask {
			count++
		}
	}
	path := filepath.Join(root, ".weft/sdlc.db")
	if s.InitialStatus == "claimed" {
		// These legacy entry cases specifically exercise the preserved claimed
		// completion contract through the real upgrade.
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		historical, err := os.ReadFile("../../internal/storage/sqlite/testdata/schema_v70.sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(historical)); err != nil {
			t.Fatal(err)
		}
		const stamp = "2026-01-01T00:00:00.123456789Z"
		if _, err := db.Exec(`INSERT INTO projects(id,name,created_at,updated_at) VALUES('project','completion',?,?)`, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO agents(id,name,last_seen,created_at) VALUES('owner','owner',?,?)`, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		for i := range count {
			id := fmt.Sprintf("legacy-%d", i)
			if _, err := db.Exec(`INSERT INTO tasks(id,project_id,title,description,status,claimed_by,claimed_at,created_at,updated_at)
				VALUES(?, 'project', 'completion', 'retained metadata', 'claimed', 'owner', ?, ?, ?)`, id, stamp, stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		opened, err := storeinit.OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = opened.Close() })
		tasks := make([]*model.Task, 0, count)
		for i := range count {
			task, err := opened.GetTask(ctx, fmt.Sprintf("legacy-%d", i))
			if err != nil {
				t.Fatal(err)
			}
			tasks = append(tasks, task)
		}
		return opened.(*sqlite.SQLiteStore), tasks
	}

	store, err := sqlite.New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "completion conformance"})
	if err != nil {
		t.Fatal(err)
	}
	svc := service.NewTaskService(service.DepsFromFullStore(store))
	tasks := make([]*model.Task, 0, count)
	for range count {
		task, err := svc.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "completion", Description: "retained metadata"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Claim(ctx, task.ID, "owner"); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusInProgress}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec("UPDATE tasks SET status=? WHERE id=?", s.InitialStatus, task.ID); err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	return store, tasks
}

func canonicalCompletionCopy(t *testing.T, copy *workflowstate.CanonicalProjectCopy) string {
	t.Helper()
	var body map[string]any
	if err := yaml.Unmarshal(sdlccontract.MustRead(copy.Canonical), &body); err != nil {
		t.Fatal(err)
	}
	body["process"].(map[string]any)["name"] = copy.Name
	// Tier-1 selects gate implementations by name; provider gate bodies cannot be copied.
	for name := range body["gates"].(map[string]any) {
		body["gates"].(map[string]any)[name] = map[string]any{}
	}
	for _, raw := range body["states"].([]any) {
		state := raw.(map[string]any)
		if setting, ok := copy.Execution[state["name"].(string)]; ok {
			state["execution"] = map[string]any{"engine": setting.Engine, "model": setting.Model, "options": setting.Options}
		}
	}
	data, err := yaml.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
