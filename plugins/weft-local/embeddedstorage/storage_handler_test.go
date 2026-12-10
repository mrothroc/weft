package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestRegisterBuiltinStorage(t *testing.T) {
	// Create a real SQLiteStore backed by an in-memory database.
	store, err := sqlite.New(t.TempDir()+"/test.db", t.TempDir(), false)
	if err != nil {
		t.Fatalf("failed to create SQLiteStore: %v", err)
	}
	defer store.Close()

	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}

	// Verify all expected methods are registered and return a response
	// (NOT_SUPPORTED is a protocol-level error, not a transport NOT_FOUND).
	allMethods := AllStorageMethods()
	if len(allMethods) == 0 {
		t.Fatal("AllStorageMethods returned empty list")
	}

	for _, pair := range allMethods {
		method, entity := pair[0], pair[1]
		t.Run(method+"/"+entity, func(t *testing.T) {
			params, err := json.Marshal(storageEntityRequest{Entity: entity})
			if err != nil {
				t.Fatalf("marshal params: %v", err)
			}

			req := &Request{
				Type:      TypeRequest,
				Component: "storage",
				Method:    method,
				Params:    params,
				RequestID: "test-" + method + "-" + entity,
			}

			resp, err := transport.Send(context.Background(), req)

			// Any ProtocolError means the handler was found and executed
			// (even NOT_FOUND from the handler itself for missing data).
			// Only a non-ProtocolError with "no handler" indicates
			// the transport couldn't route the request.
			if err != nil {
				var pe *ProtocolError
				if errors.As(err, &pe) {
					// All protocol errors are acceptable — the handler ran.
					return
				}
				t.Fatalf("unexpected error type for %s/%s: %v", method, entity, err)
			}

			// If we got a response, the handler is registered and working.
			if resp == nil {
				t.Fatalf("got nil response for %s/%s", method, entity)
			}
		})
	}
}

func TestRegisterBuiltinStorage_MissingEntity(t *testing.T) {
	store, err := sqlite.New(t.TempDir()+"/test.db", t.TempDir(), false)
	if err != nil {
		t.Fatalf("failed to create SQLiteStore: %v", err)
	}
	defer store.Close()

	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}

	// Send a request with an unknown entity.
	params, _ := json.Marshal(storageEntityRequest{Entity: "nonexistent"})
	req := &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    "list",
		Params:    params,
		RequestID: "test-missing",
	}

	_, err = transport.Send(context.Background(), req)
	if err == nil {
		t.Fatal("expected error for unknown entity, got nil")
	}

	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "NOT_FOUND" {
		t.Errorf("expected NOT_FOUND code, got %q", pe.Code)
	}
}

func TestRegisterBuiltinStorage_EmptyEntity(t *testing.T) {
	store, err := sqlite.New(t.TempDir()+"/test.db", t.TempDir(), false)
	if err != nil {
		t.Fatalf("failed to create SQLiteStore: %v", err)
	}
	defer store.Close()

	transport := NewEmbeddedTransport()
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		t.Fatalf("RegisterBuiltinStorage: %v", err)
	}

	// Send a request with no entity field.
	params, _ := json.Marshal(map[string]string{})
	req := &Request{
		Type:      TypeRequest,
		Component: "storage",
		Method:    "list",
		Params:    params,
		RequestID: "test-empty",
	}

	_, err = transport.Send(context.Background(), req)
	if err == nil {
		t.Fatal("expected error for empty entity, got nil")
	}

	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "INVALID_PARAMS" {
		t.Errorf("expected INVALID_PARAMS code, got %q", pe.Code)
	}
}

func TestRegisterBuiltinStorage_AllMethodsCoverage(t *testing.T) {
	// Verify that AllStorageMethods returns the expected count of operations.
	// CRUD entities (6 * 5 = 30) + explicit task methods (3:
	// update_lifecycle, batch_update, claim) + deps (2 * 4 = 8)
	// + review_results (5) + status_transitions (2) + task_progress (2)
	// + work_logs (2) + agents (5: create, list, get, update,
	// increment_tasks_completed)
	// + work_sessions (4: begin, end, get, list)
	// + workspaces (3) + workspace_assignments (3) = 67
	//
	// The quest CRUD entities (quests, strands, quest_journal_entries) were
	// removed when interactive quest moved to host core (.weft/quest.db): that
	// dropped 5 + 5 + 2 = 12 methods (73 -> 61) and two CRUD entities (8 -> 6).
	// Retiring the unreachable work-session attachment surface removed two more.
	methods := AllStorageMethods()
	const expectedCount = 67
	if len(methods) != expectedCount {
		t.Errorf("AllStorageMethods returned %d methods, want %d", len(methods), expectedCount)
	}

	// Verify no duplicates.
	seen := make(map[[2]string]bool)
	for _, m := range methods {
		if seen[m] {
			t.Errorf("duplicate method: %s/%s", m[0], m[1])
		}
		seen[m] = true
	}
}
