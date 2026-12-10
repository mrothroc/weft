package service

import (
	"context"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// mockJourneyStore is a test double for storage.JourneyStore.
type mockJourneyStore struct {
	listFn   func(ctx context.Context, filter storage.JourneyFilter) ([]model.Journey, error)
	getFn    func(ctx context.Context, id string) (*model.Journey, error)
	createFn func(ctx context.Context, p model.CreateJourney) (*model.Journey, error)
	updateFn func(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error)
	deleteFn func(ctx context.Context, id string) error
}

func (m *mockJourneyStore) ListJourneys(ctx context.Context, filter storage.JourneyFilter) ([]model.Journey, error) {
	if m.listFn != nil {
		return m.listFn(ctx, filter)
	}
	return nil, nil
}

func (m *mockJourneyStore) GetJourney(ctx context.Context, id string) (*model.Journey, error) {
	if m.getFn != nil {
		return m.getFn(ctx, id)
	}
	return nil, nil
}

func (m *mockJourneyStore) CreateJourney(ctx context.Context, p model.CreateJourney) (*model.Journey, error) {
	if m.createFn != nil {
		return m.createFn(ctx, p)
	}
	return nil, nil
}

func (m *mockJourneyStore) UpdateJourney(ctx context.Context, id string, p model.UpdateJourney) (*model.Journey, error) {
	if m.updateFn != nil {
		return m.updateFn(ctx, id, p)
	}
	return nil, nil
}

func (m *mockJourneyStore) DeleteJourney(ctx context.Context, id string) error {
	if m.deleteFn != nil {
		return m.deleteFn(ctx, id)
	}
	return nil
}

func TestCreateJourney_EmptyName(t *testing.T) {
	store := &mockJourneyStore{
		createFn: func(_ context.Context, _ model.CreateJourney) (*model.Journey, error) {
			t.Fatal("store.CreateJourney should not be called with empty name")
			return nil, nil
		},
	}

	svc := NewJourneyService(store)
	_, err := svc.Create(context.Background(), model.CreateJourney{Name: ""})
	if err == nil {
		t.Fatal("expected error for empty name")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestCreateJourney_InvalidPriority(t *testing.T) {
	store := &mockJourneyStore{
		createFn: func(_ context.Context, _ model.CreateJourney) (*model.Journey, error) {
			t.Fatal("store.CreateJourney should not be called with invalid priority")
			return nil, nil
		},
	}

	svc := NewJourneyService(store)

	for _, priority := range []int{-1, 11, 100} {
		_, err := svc.Create(context.Background(), model.CreateJourney{
			Name:     "Test",
			Priority: priority,
		})
		if err == nil {
			t.Fatalf("expected error for priority %d", priority)
		}
		if !errors.Is(err, model.ErrInvalid) {
			t.Errorf("priority %d: expected ErrInvalid, got: %v", priority, err)
		}
	}
}

func TestCreateJourney_NoEpic(t *testing.T) {
	var captured model.CreateJourney

	store := &mockJourneyStore{
		createFn: func(_ context.Context, p model.CreateJourney) (*model.Journey, error) {
			captured = p
			return &model.Journey{
				ID:   "j12345",
				Name: p.Name,
			}, nil
		},
	}

	svc := NewJourneyService(store)
	got, err := svc.Create(context.Background(), model.CreateJourney{
		Name:        "Standalone Journey",
		Description: "No epic needed",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.ID == "" {
		t.Error("expected non-empty ID in returned journey")
	}
	if captured.EpicID != "" {
		t.Errorf("store received EpicID %q, want empty", captured.EpicID)
	}
	if captured.Name != "Standalone Journey" {
		t.Errorf("store received Name %q, want %q", captured.Name, "Standalone Journey")
	}
}

func TestCreateJourney_Success(t *testing.T) {
	var captured model.CreateJourney

	store := &mockJourneyStore{
		createFn: func(_ context.Context, p model.CreateJourney) (*model.Journey, error) {
			captured = p
			return &model.Journey{
				ID:       "j12345",
				EpicID:   p.EpicID,
				Name:     p.Name,
				Priority: p.Priority,
			}, nil
		},
	}

	svc := NewJourneyService(store)
	got, err := svc.Create(context.Background(), model.CreateJourney{
		EpicID:      "epic-1",
		Name:        "User Login Flow",
		Description: "End-to-end login",
		Priority:    3,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got.ID == "" {
		t.Error("expected non-empty ID in returned journey")
	}
	if captured.EpicID != "epic-1" {
		t.Errorf("store received EpicID %q, want %q", captured.EpicID, "epic-1")
	}
	if captured.Name != "User Login Flow" {
		t.Errorf("store received Name %q, want %q", captured.Name, "User Login Flow")
	}
	if captured.Priority != 3 {
		t.Errorf("store received Priority %d, want %d", captured.Priority, 3)
	}
}

func TestUpdateJourney_InvalidStatus(t *testing.T) {
	bogus := "bogus"

	store := &mockJourneyStore{
		updateFn: func(_ context.Context, _ string, _ model.UpdateJourney) (*model.Journey, error) {
			t.Fatal("store.UpdateJourney should not be called with invalid status")
			return nil, nil
		},
	}

	svc := NewJourneyService(store)
	_, err := svc.Update(context.Background(), "j1", model.UpdateJourney{Status: &bogus})
	if err == nil {
		t.Fatal("expected error for invalid status")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}

func TestUpdateJourney_Success(t *testing.T) {
	validStatuses := []string{"active", "completed", "cancelled", "on_hold"}

	for _, status := range validStatuses {
		t.Run(status, func(t *testing.T) {
			s := status // capture loop variable
			store := &mockJourneyStore{
				updateFn: func(_ context.Context, _ string, p model.UpdateJourney) (*model.Journey, error) {
					return &model.Journey{ID: "j1", Status: *p.Status}, nil
				},
			}

			svc := NewJourneyService(store)
			got, err := svc.Update(context.Background(), "j1", model.UpdateJourney{Status: &s})
			if err != nil {
				t.Fatalf("Update with %q: %v", status, err)
			}
			if got.Status != status {
				t.Errorf("returned status: got %q, want %q", got.Status, status)
			}
		})
	}
}

func TestUpdateJourney_InvalidPriority(t *testing.T) {
	invalidPriority := 0

	store := &mockJourneyStore{
		updateFn: func(_ context.Context, _ string, _ model.UpdateJourney) (*model.Journey, error) {
			t.Fatal("store.UpdateJourney should not be called with invalid priority")
			return nil, nil
		},
	}

	svc := NewJourneyService(store)
	_, err := svc.Update(context.Background(), "j1", model.UpdateJourney{Priority: &invalidPriority})
	if err == nil {
		t.Fatal("expected error for invalid priority")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected ErrInvalid, got: %v", err)
	}
}
