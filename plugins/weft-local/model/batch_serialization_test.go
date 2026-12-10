package model_test

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/model"
)

func TestBatchTaskFilter_JSON(t *testing.T) {
	input := `{"project_id":"proj-1","status":"todo"}`
	var f model.BatchTaskFilter
	if err := json.Unmarshal([]byte(input), &f); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if f.ProjectID != "proj-1" {
		t.Errorf("project_id = %q, want %q", f.ProjectID, "proj-1")
	}
	if f.Status != "todo" {
		t.Errorf("status = %q, want %q", f.Status, "todo")
	}
}

func TestBatchTaskUpdate_JSON(t *testing.T) {
	input := `{"status":"cancelled","priority":"low"}`
	var u model.BatchTaskUpdate
	if err := json.Unmarshal([]byte(input), &u); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if u.Status == nil || *u.Status != "cancelled" {
		t.Errorf("status = %v, want cancelled", u.Status)
	}
	if u.Priority == nil || *u.Priority != "low" {
		t.Errorf("priority = %v, want low", u.Priority)
	}
}

func TestBatchTaskFilter_JSON_InvalidReturnsError(t *testing.T) {
	var f model.BatchTaskFilter
	err := json.Unmarshal([]byte("not-json"), &f)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestBatchTaskUpdate_JSON_InvalidReturnsError(t *testing.T) {
	var u model.BatchTaskUpdate
	err := json.Unmarshal([]byte("not-json"), &u)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

// TestTasksBatchCmd_Registered + TestTasksBatchCmd_HasRequiredFlags were
// removed in an earlier refactor. The `weft tasks batch`
// subcommand is now built by the pluginproxy at startup from the weft-local
// plugin's schemas/tasks.json action enum. The proxy-side coverage lives in
// internal/cli/pluginproxy/register_test.go's TestRegister_BuildsActionSubcommands
// (action enum -> subcommand wiring) and TestRegister_MarksSchemaRequiredFlags
// (schema `required` -> --flag required wiring). The plugin's tasks tool
// dispatch is exercised in plugins/weft-local live handler tests.
