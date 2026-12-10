package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

func TestReleaseStatusSchemaParity(t *testing.T) {
	data, err := schemas.Read("releases")
	if err != nil {
		t.Fatal(err)
	}
	actions, err := paramcontract.Actions("releases", data)
	if err != nil {
		t.Fatal(err)
	}
	statuses := model.ReleaseStatuses()
	if len(statuses) == 0 {
		t.Fatal("releases: runtime status set is empty")
	}
	for _, action := range []string{"list", "create", "update", "review_train"} {
		t.Run(action, func(t *testing.T) {
			name := "releases." + action + ".status"
			status, ok := actions[action]["status"].(map[string]any)
			if !ok {
				t.Fatalf("%s: missing status schema", name)
			}
			values, ok := status["enum"].([]any)
			if !ok || len(values) == 0 {
				t.Fatalf("%s: missing or empty enum", name)
			}
			advertised := make(map[string]bool, len(values))
			for _, value := range values {
				s, ok := value.(string)
				if !ok {
					t.Fatalf("%s: enum value %v is not a string", name, value)
				}
				advertised[s] = true
			}
			for _, s := range statuses {
				if !advertised[s] {
					t.Errorf("%s: runtime value %q missing from enum", name, s)
				}
			}
			for _, value := range values {
				s := value.(string)
				if !model.IsReleaseStatus(s) {
					t.Errorf("%s: advertised value %q missing from runtime status set", name, s)
				}
			}
		})
	}
}

// TestReleaseCreateThreadsStatus is the positive control for the
// releases.create `status` parameter: the handler must forward a
// caller-supplied status into model.CreateRelease so the persisted release
// carries it, instead of falling through to the storage default "planned".
//
// The last arm is the discriminating one: an invalid status must be refused at
// the handler boundary with INVALID_PARAMS. That refusal is produced by
// ReleaseService.Create's model.IsReleaseStatus check, so it is only reachable
// if the value really reaches the service — a handler that silently dropped
// status would accept "bogus" and persist a planned release.
func TestReleaseCreateThreadsStatus(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	res, err := p.HandleRequest(ctx, "projects", mustMarshal(t, map[string]any{
		"action": "create", "name": "release-status fixture",
	}))
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	var proj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res, &proj); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}
	if proj.ID == "" {
		t.Fatalf("project create did not return an id: %s", res)
	}

	res, err = p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
		"action": "create", "project_id": proj.ID, "name": "r-in-progress", "status": "in_progress",
	}))
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	type releaseResult struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	var created releaseResult
	if err := json.Unmarshal(res, &created); err != nil {
		t.Fatalf("unmarshal release: %v", err)
	}
	if created.ID == "" {
		t.Fatalf("release create did not return an id: %s", res)
	}
	if created.Status != "in_progress" {
		t.Errorf("create response status = %q, want in_progress", created.Status)
	}

	// Independent read-back, so the assertion does not depend on the create
	// response echoing what the handler was handed.
	got, err := p.services.entity.Releases.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("get release: %v", err)
	}
	t.Logf("read-back: status=%s (storage default would be %s)", got.Status, model.ReleaseStatusPlanned)
	if got.Status != "in_progress" {
		t.Errorf("persisted status = %q, want in_progress", got.Status)
	}

	// Omitted status still takes the storage default.
	res, err = p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
		"action": "create", "project_id": proj.ID, "name": "r-default",
	}))
	if err != nil {
		t.Fatalf("create release without status: %v", err)
	}
	if err := json.Unmarshal(res, &created); err != nil {
		t.Fatalf("unmarshal default release: %v", err)
	}
	defaultRelease, err := p.services.entity.Releases.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("get default release: %v", err)
	}
	if defaultRelease.Status != string(model.ReleaseStatusPlanned) {
		t.Errorf("omitted status persisted %q, want %s", defaultRelease.Status, model.ReleaseStatusPlanned)
	}

	t.Run("archived", func(t *testing.T) {
		status := string(model.ReleaseStatusArchived)
		res, err := p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
			"action": "create", "project_id": proj.ID, "name": "r-archived", "status": status,
		}))
		if err != nil {
			t.Fatalf("create archived release: %v", err)
		}
		var archived releaseResult
		if err := json.Unmarshal(res, &archived); err != nil {
			t.Fatalf("unmarshal archived release: %v", err)
		}
		if archived.ID == "" || archived.Status != status {
			t.Fatalf("create archived release returned %+v", archived)
		}
		got, err := p.services.entity.Releases.Get(ctx, archived.ID)
		if err != nil {
			t.Fatalf("get archived release: %v", err)
		}
		t.Logf("read-back: status=%s", got.Status)
		if got.Status != status {
			t.Errorf("persisted status = %q, want %q", got.Status, status)
		}
	})

	// Discriminating arm: an invalid status reaches ReleaseService.Create and is
	// refused with INVALID_PARAMS. Note the assertion is on the ProtocolError
	// code, not errors.Is(err, model.ErrInvalid): mapError builds a fresh
	// ProtocolError and deliberately does not preserve the wrapped chain.
	res, err = p.HandleRequest(ctx, "releases", mustMarshal(t, map[string]any{
		"action": "create", "project_id": proj.ID, "name": "r-bogus", "status": "bogus",
	}))
	if err == nil {
		t.Fatalf("create with invalid status succeeded: %s", res)
	}
	var protocol *ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != "INVALID_PARAMS" ||
		!strings.Contains(protocol.Message, `invalid status "bogus"`) {
		t.Errorf("create with invalid status error = %v, want named INVALID_PARAMS for status", err)
	}
	t.Logf("invalid-status refusal: %v", err)
}
