package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	plugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// setupProjectTestTransport creates an in-memory SQLite store and registers
// all builtin storage handlers on an EmbeddedTransport.
func setupProjectTestTransport(t *testing.T) *EmbeddedTransport {
	t.Helper()
	store, err := sqlite.New(t.TempDir()+"/test.db", t.TempDir(), false)
	if err != nil {
		t.Fatalf("failed to create SQLiteStore: %v", err)
	}
	t.Cleanup(func() { store.Close() })

	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}
	return transport
}

// sendStorageRequest is a test helper that sends a storage protocol request
// and returns the raw result or error.
func sendStorageRequest(t *testing.T, transport *EmbeddedTransport, method string, payload any, runtimeContext ...json.RawMessage) (json.RawMessage, error) {
	t.Helper()
	params, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	req := &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    method,
		Params:    params,
		RequestID: "test-" + method,
	}
	if len(runtimeContext) != 0 {
		req.RuntimeContext = runtimeContext[0]
	}
	resp, err := transport.Send(context.Background(), req)
	if err != nil {
		return nil, err
	}
	return resp.Result, nil
}

// --- Project CRUD round-trip ---

func TestStorageHandler_Project(t *testing.T) {
	transport := setupProjectTestTransport(t)

	// CREATE
	var created model.Project
	result, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "projects",
		Body:   model.CreateProject{Name: "Test Project", Description: "A test"},
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if err := json.Unmarshal(result, &created); err != nil {
		t.Fatalf("unmarshal created project: %v", err)
	}
	if created.Name != "Test Project" {
		t.Errorf("name = %q, want %q", created.Name, "Test Project")
	}
	if created.ID == "" {
		t.Fatal("created project has empty ID")
	}

	// GET
	var got model.Project
	result, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "projects",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("get project: %v", err)
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("unmarshal got project: %v", err)
	}
	if got.ID != created.ID {
		t.Errorf("got ID = %q, want %q", got.ID, created.ID)
	}
	if got.Name != "Test Project" {
		t.Errorf("got name = %q, want %q", got.Name, "Test Project")
	}

	// LIST
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "projects",
	})
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	// Result is wrapped in {"data": [...]}
	var envelope struct {
		Data []model.Project `json:"data"`
	}
	if err := json.Unmarshal(result, &envelope); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(envelope.Data) != 1 {
		t.Fatalf("list returned %d projects, want 1", len(envelope.Data))
	}
	if envelope.Data[0].ID != created.ID {
		t.Errorf("list[0].ID = %q, want %q", envelope.Data[0].ID, created.ID)
	}

	// UPDATE
	newName := "Updated Project"
	var updated model.Project
	result, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "projects",
		ID:     created.ID,
		Body:   model.UpdateProject{Name: &newName},
	})
	if err != nil {
		t.Fatalf("update project: %v", err)
	}
	if err := json.Unmarshal(result, &updated); err != nil {
		t.Fatalf("unmarshal updated project: %v", err)
	}
	if updated.Name != newName {
		t.Errorf("updated name = %q, want %q", updated.Name, newName)
	}

	// DELETE
	_, err = sendStorageRequest(t, transport, "delete", plugin.EntityRequest{
		Entity: "projects",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("delete project: %v", err)
	}

	// Verify deleted - GET should return NOT_FOUND
	_, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "projects",
		ID:     created.ID,
	})
	if err == nil {
		t.Fatal("expected error after delete, got nil")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND after delete, got: %v", err)
	}
}

// --- Epic CRUD round-trip ---

func TestStorageHandler_Epic(t *testing.T) {
	transport := setupProjectTestTransport(t)

	// First create a project for the epic's project_id
	var project model.Project
	result, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "projects",
		Body:   model.CreateProject{Name: "Epic Parent Project", Description: "parent"},
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if err := json.Unmarshal(result, &project); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}

	// CREATE
	var created model.Epic
	result, err = sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "epics",
		Body:   model.CreateEpic{ProjectID: project.ID, Name: "Test Epic", Description: "An epic"},
	})
	if err != nil {
		t.Fatalf("create epic: %v", err)
	}
	if err := json.Unmarshal(result, &created); err != nil {
		t.Fatalf("unmarshal created epic: %v", err)
	}
	if created.Name != "Test Epic" {
		t.Errorf("name = %q, want %q", created.Name, "Test Epic")
	}
	if created.ID == "" {
		t.Fatal("created epic has empty ID")
	}

	// GET
	var got model.Epic
	result, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "epics",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("get epic: %v", err)
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("unmarshal got epic: %v", err)
	}
	if got.ID != created.ID {
		t.Errorf("got ID = %q, want %q", got.ID, created.ID)
	}

	// LIST with filter
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "epics",
		Filter: storage.EpicFilter{ProjectID: project.ID},
	})
	if err != nil {
		t.Fatalf("list epics: %v", err)
	}
	var epicEnvelope struct {
		Data []model.Epic `json:"data"`
	}
	if err := json.Unmarshal(result, &epicEnvelope); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(epicEnvelope.Data) != 1 {
		t.Fatalf("list returned %d epics, want 1", len(epicEnvelope.Data))
	}

	// UPDATE
	newName := "Updated Epic"
	var updated model.Epic
	result, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "epics",
		ID:     created.ID,
		Body:   model.UpdateEpic{Name: &newName},
	})
	if err != nil {
		t.Fatalf("update epic: %v", err)
	}
	if err := json.Unmarshal(result, &updated); err != nil {
		t.Fatalf("unmarshal updated epic: %v", err)
	}
	if updated.Name != newName {
		t.Errorf("updated name = %q, want %q", updated.Name, newName)
	}

	// DELETE
	_, err = sendStorageRequest(t, transport, "delete", plugin.EntityRequest{
		Entity: "epics",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("delete epic: %v", err)
	}

	// Verify deleted
	_, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "epics",
		ID:     created.ID,
	})
	if err == nil {
		t.Fatal("expected error after delete, got nil")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND after delete, got: %v", err)
	}
}

// --- Journey CRUD round-trip ---

func TestStorageHandler_Journey(t *testing.T) {
	transport := setupProjectTestTransport(t)

	// Create a project and epic for the journey
	var project model.Project
	result, err := sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "projects",
		Body:   model.CreateProject{Name: "Journey Parent Project", Description: "parent"},
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	if err := json.Unmarshal(result, &project); err != nil {
		t.Fatalf("unmarshal project: %v", err)
	}

	var epic model.Epic
	result, err = sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "epics",
		Body:   model.CreateEpic{ProjectID: project.ID, Name: "Journey Parent Epic"},
	})
	if err != nil {
		t.Fatalf("create epic: %v", err)
	}
	if err := json.Unmarshal(result, &epic); err != nil {
		t.Fatalf("unmarshal epic: %v", err)
	}

	// CREATE
	var created model.Journey
	result, err = sendStorageRequest(t, transport, "create", plugin.EntityRequest{
		Entity: "journeys",
		Body:   model.CreateJourney{EpicID: epic.ID, Name: "Test Journey", Description: "A journey"},
	})
	if err != nil {
		t.Fatalf("create journey: %v", err)
	}
	if err := json.Unmarshal(result, &created); err != nil {
		t.Fatalf("unmarshal created journey: %v", err)
	}
	if created.Name != "Test Journey" {
		t.Errorf("name = %q, want %q", created.Name, "Test Journey")
	}
	if created.ID == "" {
		t.Fatal("created journey has empty ID")
	}

	// GET
	var got model.Journey
	result, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "journeys",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("get journey: %v", err)
	}
	if err := json.Unmarshal(result, &got); err != nil {
		t.Fatalf("unmarshal got journey: %v", err)
	}
	if got.ID != created.ID {
		t.Errorf("got ID = %q, want %q", got.ID, created.ID)
	}

	// LIST with filter
	result, err = sendStorageRequest(t, transport, "list", plugin.EntityRequest{
		Entity: "journeys",
		Filter: storage.JourneyFilter{ProjectID: project.ID, EpicID: epic.ID},
	})
	if err != nil {
		t.Fatalf("list journeys: %v", err)
	}
	var journeyEnvelope struct {
		Data []model.Journey `json:"data"`
	}
	if err := json.Unmarshal(result, &journeyEnvelope); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if len(journeyEnvelope.Data) != 1 {
		t.Fatalf("list returned %d journeys, want 1", len(journeyEnvelope.Data))
	}

	// UPDATE
	newName := "Updated Journey"
	var updated model.Journey
	result, err = sendStorageRequest(t, transport, "update", plugin.EntityRequest{
		Entity: "journeys",
		ID:     created.ID,
		Body:   model.UpdateJourney{Name: &newName},
	})
	if err != nil {
		t.Fatalf("update journey: %v", err)
	}
	if err := json.Unmarshal(result, &updated); err != nil {
		t.Fatalf("unmarshal updated journey: %v", err)
	}
	if updated.Name != newName {
		t.Errorf("updated name = %q, want %q", updated.Name, newName)
	}

	// DELETE
	_, err = sendStorageRequest(t, transport, "delete", plugin.EntityRequest{
		Entity: "journeys",
		ID:     created.ID,
	})
	if err != nil {
		t.Fatalf("delete journey: %v", err)
	}

	// Verify deleted
	_, err = sendStorageRequest(t, transport, "get", plugin.EntityRequest{
		Entity: "journeys",
		ID:     created.ID,
	})
	if err == nil {
		t.Fatal("expected error after delete, got nil")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND after delete, got: %v", err)
	}
}
