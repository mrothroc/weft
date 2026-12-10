package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// mockEpicStore is a test double for storage.EpicStore.
type mockEpicStore struct {
	listFn   func(ctx context.Context, filter storage.EpicFilter) ([]model.Epic, error)
	getFn    func(ctx context.Context, id string) (*model.Epic, error)
	createFn func(ctx context.Context, p model.CreateEpic) (*model.Epic, error)
	updateFn func(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error)
	deleteFn func(ctx context.Context, id string) error
}

func (m *mockEpicStore) ListEpics(ctx context.Context, filter storage.EpicFilter) ([]model.Epic, error) {
	if m.listFn != nil {
		return m.listFn(ctx, filter)
	}
	return nil, nil
}

func (m *mockEpicStore) GetEpic(ctx context.Context, id string) (*model.Epic, error) {
	if m.getFn != nil {
		return m.getFn(ctx, id)
	}
	return nil, nil
}

func (m *mockEpicStore) CreateEpic(ctx context.Context, p model.CreateEpic) (*model.Epic, error) {
	if m.createFn != nil {
		return m.createFn(ctx, p)
	}
	return nil, nil
}

func (m *mockEpicStore) UpdateEpic(ctx context.Context, id string, p model.UpdateEpic) (*model.Epic, error) {
	if m.updateFn != nil {
		return m.updateFn(ctx, id, p)
	}
	return nil, nil
}

func (m *mockEpicStore) DeleteEpic(ctx context.Context, id string) error {
	if m.deleteFn != nil {
		return m.deleteFn(ctx, id)
	}
	return nil
}

func TestCreateEpic_EmptyName(t *testing.T) {
	store := &mockEpicStore{
		createFn: func(_ context.Context, _ model.CreateEpic) (*model.Epic, error) {
			t.Fatal("store.CreateEpic should not be called with empty name")
			return nil, nil
		},
	}

	svc := NewEpicService(store)
	_, err := svc.Create(context.Background(), model.CreateEpic{ProjectID: "proj-1", Name: ""})
	if err == nil {
		t.Fatal("expected error for empty name")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestCreateEpic_EmptyProjectID(t *testing.T) {
	store := &mockEpicStore{
		createFn: func(_ context.Context, _ model.CreateEpic) (*model.Epic, error) {
			t.Fatal("store.CreateEpic should not be called with empty project_id")
			return nil, nil
		},
	}

	svc := NewEpicService(store)
	_, err := svc.Create(context.Background(), model.CreateEpic{ProjectID: "", Name: "Some Epic"})
	if err == nil {
		t.Fatal("expected error for empty project_id")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestCreateEpic_InvalidPriority(t *testing.T) {
	store := &mockEpicStore{
		createFn: func(_ context.Context, _ model.CreateEpic) (*model.Epic, error) {
			t.Fatal("store.CreateEpic should not be called with invalid priority")
			return nil, nil
		},
	}

	svc := NewEpicService(store)

	// Priority too high.
	_, err := svc.Create(context.Background(), model.CreateEpic{
		ProjectID: "proj-1",
		Name:      "Bad Priority",
		Priority:  11,
	})
	if err == nil {
		t.Fatal("expected error for priority 11")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}

	// Priority too low (negative).
	_, err = svc.Create(context.Background(), model.CreateEpic{
		ProjectID: "proj-1",
		Name:      "Bad Priority",
		Priority:  -1,
	})
	if err == nil {
		t.Fatal("expected error for priority -1")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestCreateEpic_Success(t *testing.T) {
	var captured model.CreateEpic

	store := &mockEpicStore{
		createFn: func(_ context.Context, p model.CreateEpic) (*model.Epic, error) {
			captured = p
			return &model.Epic{
				ID:        "epic12345",
				ProjectID: p.ProjectID,
				Name:      p.Name,
				Priority:  p.Priority,
			}, nil
		},
	}

	svc := NewEpicService(store)
	got, err := svc.Create(context.Background(), model.CreateEpic{
		ProjectID:          "proj-1",
		Name:               "Auth Epic",
		Description:        "Authentication flows",
		Priority:           3,
		AcceptanceCriteria: "All auth passes",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.ID == "" {
		t.Error("expected non-empty ID in returned epic")
	}
	if captured.ProjectID != "proj-1" {
		t.Errorf("store received ProjectID %q, want %q", captured.ProjectID, "proj-1")
	}
	if captured.Name != "Auth Epic" {
		t.Errorf("store received Name %q, want %q", captured.Name, "Auth Epic")
	}
	if captured.Description != "Authentication flows" {
		t.Errorf("store received Description %q, want %q", captured.Description, "Authentication flows")
	}
	if captured.Priority != 3 {
		t.Errorf("store received Priority %d, want %d", captured.Priority, 3)
	}
}

func TestCreateEpic_ZeroPriorityAllowed(t *testing.T) {
	store := &mockEpicStore{
		createFn: func(_ context.Context, p model.CreateEpic) (*model.Epic, error) {
			return &model.Epic{ID: "epic1", ProjectID: p.ProjectID, Name: p.Name, Priority: 5}, nil
		},
	}

	svc := NewEpicService(store)
	_, err := svc.Create(context.Background(), model.CreateEpic{
		ProjectID: "proj-1",
		Name:      "Default Priority Epic",
		Priority:  0, // 0 means use default
	})
	if err != nil {
		t.Fatalf("Create with priority 0 should succeed: %v", err)
	}
}

func TestUpdateEpic_InvalidStatus(t *testing.T) {
	bogus := "bogus"

	store := &mockEpicStore{
		updateFn: func(_ context.Context, _ string, _ model.UpdateEpic) (*model.Epic, error) {
			t.Fatal("store.UpdateEpic should not be called with invalid status")
			return nil, nil
		},
	}

	svc := NewEpicService(store)
	_, err := svc.Update(context.Background(), "epic1", model.UpdateEpic{Status: &bogus})
	if err == nil {
		t.Fatal("expected error for invalid status")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestUpdateEpic_InvalidPriority(t *testing.T) {
	store := &mockEpicStore{
		updateFn: func(_ context.Context, _ string, _ model.UpdateEpic) (*model.Epic, error) {
			t.Fatal("store.UpdateEpic should not be called with invalid priority")
			return nil, nil
		},
	}

	svc := NewEpicService(store)

	badPriority := 0
	_, err := svc.Update(context.Background(), "epic1", model.UpdateEpic{Priority: &badPriority})
	if err == nil {
		t.Fatal("expected error for priority 0 in update")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}

	badPriority = 11
	_, err = svc.Update(context.Background(), "epic1", model.UpdateEpic{Priority: &badPriority})
	if err == nil {
		t.Fatal("expected error for priority 11 in update")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestUpdateEpic_Success(t *testing.T) {
	validStatuses := []string{"active", "completed", "cancelled", "on_hold", "planned"}

	for _, status := range validStatuses {
		t.Run(status, func(t *testing.T) {
			s := status
			store := &mockEpicStore{
				updateFn: func(_ context.Context, _ string, p model.UpdateEpic) (*model.Epic, error) {
					return &model.Epic{ID: "epic1", Status: *p.Status}, nil
				},
			}

			svc := NewEpicService(store)
			got, err := svc.Update(context.Background(), "epic1", model.UpdateEpic{Status: &s})
			if err != nil {
				t.Fatalf("Update with %q: %v", status, err)
			}
			if got.Status != status {
				t.Errorf("returned status: got %q, want %q", got.Status, status)
			}
		})
	}
}

func TestEpicGetDelegatesToStore(t *testing.T) {
	var capturedID string

	store := &mockEpicStore{
		getFn: func(_ context.Context, id string) (*model.Epic, error) {
			capturedID = id
			return &model.Epic{ID: id, Name: "Found"}, nil
		},
	}

	svc := NewEpicService(store)
	got, err := svc.Get(context.Background(), "epic123")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if capturedID != "epic123" {
		t.Errorf("store received ID %q, want %q", capturedID, "epic123")
	}
	if got.Name != "Found" {
		t.Errorf("Name: got %q, want %q", got.Name, "Found")
	}
}

func TestEpicDeletePropagatesErrNotFound(t *testing.T) {
	store := &mockEpicStore{
		deleteFn: func(_ context.Context, id string) error {
			return model.ErrNotFound
		},
	}

	svc := NewEpicService(store)
	err := svc.Delete(context.Background(), "nonexistent")
	if err == nil {
		t.Fatal("expected error from delete")
	}
	if !errors.Is(err, model.ErrNotFound) {
		t.Errorf("expected ErrNotFound, got: %v", err)
	}
}

func TestEpicListDelegatesToStore(t *testing.T) {
	var capturedFilter storage.EpicFilter

	store := &mockEpicStore{
		listFn: func(_ context.Context, filter storage.EpicFilter) ([]model.Epic, error) {
			capturedFilter = filter
			return []model.Epic{
				{ID: "epic1", Name: "Auth"},
				{ID: "epic2", Name: "Payments"},
			}, nil
		},
	}

	svc := NewEpicService(store)
	got, err := svc.List(context.Background(), storage.EpicFilter{ProjectID: "proj-1", Status: "active"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if capturedFilter.ProjectID != "proj-1" {
		t.Errorf("filter ProjectID: got %q, want %q", capturedFilter.ProjectID, "proj-1")
	}
	if capturedFilter.Status != "active" {
		t.Errorf("filter Status: got %q, want %q", capturedFilter.Status, "active")
	}
	if len(got) != 2 {
		t.Errorf("expected 2 epics, got %d", len(got))
	}
}
