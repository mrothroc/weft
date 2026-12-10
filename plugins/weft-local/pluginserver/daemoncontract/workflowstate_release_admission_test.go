package daemoncontract_test

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/sdlc-contract/workflowstate"
)

func observeReleaseAdmission(t *testing.T, s workflowstate.Scenario) workflowstate.Observation {
	t.Helper()
	ctx := t.Context()
	root := t.TempDir()
	store, err := storeinit.OpenSQLite(filepath.Join(root, "tasks.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	project, err := store.CreateProject(ctx, model.CreateProject{Name: "Release admission", ProcessName: s.Definition.Canonical})
	if err != nil {
		t.Fatal(err)
	}
	release, err := store.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "Release", Status: s.ReleaseStatus})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "Task", Status: s.InitialStatus})
	if err != nil {
		t.Fatal(err)
	}
	var observed workflowstate.Observation
	for _, op := range s.Operations {
		args := map[string]any{"task_id": task.ID, "agent_id": "owner"}
		tool := "tasks"
		switch op.Kind {
		case "claim":
			args["action"] = "claim"
		case "activate_release":
			tool = "releases"
			args = map[string]any{"action": "update", "release_id": release.ID, "status": "in_progress"}
		case "begin_release_checked":
			args["action"], args["status"] = "update", "in_progress"
		case "finish_release_checked":
			args["action"], args["summary"] = "complete", "done"
		default:
			t.Fatalf("unknown release admission operation: %s", op.Kind)
		}
		if op.ReleaseApproval != nil {
			args["claim_waiver_approved_by"] = op.ReleaseApproval.ApprovedBy
			args["claim_waiver_reason"] = op.ReleaseApproval.Reason
		}
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		before, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		_, operationErr := p.HandleRequest(ctx, tool, raw)
		row, err := store.GetTask(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		result := workflowstate.Result{Status: string(row.Status), Owner: row.ClaimedBy}
		if operationErr != nil {
			var refusal *weftlocal.ProtocolError
			if !errors.As(operationErr, &refusal) {
				t.Fatal(operationErr)
			}
			result.Code, result.Message = refusal.Code, refusal.Message
			result.ErrorKind, _ = refusal.Details["error_kind"].(string)
		}
		after, err := store.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
		if err != nil {
			t.Fatal(err)
		}
		for _, history := range after[len(before):] {
			if history.ActionAudit == nil {
				continue
			}
			if waiver, ok := history.ActionAudit.Approvals["claim_waiver"]; ok {
				result.ReleaseApproval = &workflowstate.ApprovalPair{ApprovedBy: waiver.ApprovedBy, Reason: waiver.Reason}
			}
		}
		observed.Steps = append(observed.Steps, result)
	}
	wire, err := json.Marshal(struct {
		Scenario    workflowstate.Scenario
		Observation workflowstate.Observation
	}{s, observed})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("release-admission-corpus: %s", wire)
	return observed
}
