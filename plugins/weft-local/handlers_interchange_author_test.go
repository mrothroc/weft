package weftlocal

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestInterchangeDesignAuthorRoundTripFidelity(t *testing.T) {
	source := testPlugin(t)
	target := testPlugin(t)
	ctx := context.Background()

	project, err := source.services.entity.Projects.Create(ctx, model.CreateProject{Name: "Author round-trip"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	task, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "Portable design"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	design, err := source.services.workflow.Designs.Create(ctx, model.CreateDesign{
		TaskID:  task.ID,
		Content: designAuthorTestContent,
		Author:  "agent-exported",
	})
	if err != nil {
		t.Fatalf("CreateDesign: %v", err)
	}

	output := filepath.Join(t.TempDir(), "author-round-trip.json")
	if _, err := source.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export",
		"output": output,
	})); err != nil {
		t.Fatalf("export: %v", err)
	}
	exportedData, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !strings.Contains(string(exportedData), `"author": "agent-exported"`) &&
		!strings.Contains(string(exportedData), `"author":"agent-exported"`) {
		t.Fatalf("exported envelope dropped design author: %s", exportedData)
	}

	result, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   output,
	}))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	var imported struct {
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(result, &imported); err != nil {
		t.Fatalf("unmarshal import result: %v", err)
	}
	targetDesignID := requireTargetID(t, imported.SourceToTarget, design.ID)
	got, err := target.services.workflow.Designs.Get(ctx, targetDesignID)
	if err != nil {
		t.Fatalf("Get imported design: %v", err)
	}
	if got.Author != "agent-exported" {
		t.Fatalf("imported author = %q, want agent-exported", got.Author)
	}
}

func TestInterchangeOldEnvelopeWithoutDesignAuthorImportsEmpty(t *testing.T) {
	target := testPlugin(t)
	ctx := context.Background()
	env := syncinterchange.NewEnvelope()
	env.Projects = []syncinterchange.Project{{SourceID: "project-old", Name: "Old project"}}
	env.Tasks = []syncinterchange.Task{{
		SourceID:        "task-old",
		ProjectSourceID: "project-old",
		Title:           "Old task",
	}}
	env.Designs = []syncinterchange.Design{{
		SourceID:     "design-old",
		TaskSourceID: "task-old",
		Content:      designAuthorTestContent,
	}}
	data, err := syncinterchange.Marshal(env)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(data), `"author"`) {
		t.Fatalf("legacy fixture unexpectedly contains author key: %s", data)
	}
	path := filepath.Join(t.TempDir(), "pre-author-envelope.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	result, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   path,
	}))
	if err != nil {
		t.Fatalf("import old envelope: %v", err)
	}
	var imported struct {
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(result, &imported); err != nil {
		t.Fatalf("unmarshal import result: %v", err)
	}
	targetDesignID := requireTargetID(t, imported.SourceToTarget, "design-old")
	got, err := target.services.workflow.Designs.Get(ctx, targetDesignID)
	if err != nil {
		t.Fatalf("Get imported design: %v", err)
	}
	if got.Author != "" {
		t.Fatalf("imported legacy author = %q, want empty UNDETERMINED value", got.Author)
	}
}
