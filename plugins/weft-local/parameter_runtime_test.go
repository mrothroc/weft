package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
)

func TestParameterRuntimeRefusal(t *testing.T) {
	p := testPlugin(t)
	for _, tc := range []struct{ tool, raw, field string }{
		{"ping", `{"action":"echo","message":"hello","discarded":0}`, "discarded"},
		{"projects", `{"action":"get","project_id":"absent","priority":null}`, "priority"},
		{"tasks", `{"action":"update","task_id":"absent","update_fields":{"future":false}}`, "update_fields.future"},
		{"tasks", `{"action":"create","name":"invalid lifecycle bypass","status":"completed"}`, "status"},
		{"code", `{"action":"review","code_files":"main.go","guidance":"focus on errors","provider_id":"ignored"}`, "provider_id"},
	} {
		t.Run(tc.tool+"/"+tc.field, func(t *testing.T) {
			_, err := p.HandleRequest(context.Background(), tc.tool, json.RawMessage(tc.raw))
			var protocol *ProtocolError
			if !errors.As(err, &protocol) || protocol.Code != "INVALID_PARAMS" || !strings.Contains(protocol.Message, `parameter "`+tc.field+`"`) {
				t.Fatalf("expected named INVALID_PARAMS, got %v", err)
			}
			t.Log(err)
		})
	}
	raw, err := p.HandleRequest(context.Background(), "ping", json.RawMessage(`{"action":"echo","message":"positive control"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "positive control") {
		t.Fatalf("echo did not act: %s", raw)
	}
	t.Logf("positive control: %s", raw)
	// Every suppressed triple must be rejected even when its supplied value is null.
	for _, entry := range paramcontract.Baseline {
		value := map[string]any{entry.Parameter: nil, "action": entry.Action}
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := paramcontract.RefuseUnknown(entry.Tool+"."+entry.Action, raw); err == nil {
			t.Errorf("accepted baseline %s.%s.%s", entry.Tool, entry.Action, entry.Parameter)
		}
	}
}

func TestBatchAdvertisedUpdateFieldsReadBack(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	project, err := p.services.entity.Projects.Create(ctx, model.CreateProject{Name: "batch fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := p.services.entity.Tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "before"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.HandleRequest(ctx, "tasks", mustMarshal(t, map[string]any{"action": "batch", "filter": map[string]any{"project_id": project.ID}, "update_fields": map[string]any{"estimated_hours": 5}}))
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.services.entity.Tasks.Get(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.EstimatedHours != 5 {
		t.Fatalf("read-back hours=%g response=%s", got.EstimatedHours, raw)
	}
}

func TestReleaseHealthConsumesInclude(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	project, err := p.services.entity.Projects.Create(ctx, model.CreateProject{Name: "health fixture"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := p.services.entity.Releases.Create(ctx, model.CreateRelease{ProjectID: project.ID, Name: "release"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.services.entity.Tasks.Create(ctx, model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "task"})
	if err != nil {
		t.Fatal(err)
	}
	for _, include := range []string{"project", "tasks", "full"} {
		raw, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{"action": "health", "release_id": release.ID, "include": include}))
		if err != nil {
			t.Fatal(err)
		}
		var got map[string]any
		if err = json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		_, projectPresent := got["project"]
		_, tasksPresent := got["tasks"]
		if projectPresent != (include != "tasks") || tasksPresent != (include != "project") {
			t.Fatalf("include=%s response=%s", include, raw)
		}
	}
}
