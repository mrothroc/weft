package weftlocal

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func rootEscalationPlugin(t *testing.T) (*Plugin, string) {
	t.Helper()
	root := t.TempDir()
	selected := filepath.Join(root, "fixture.db")
	seed, err := storeinit.OpenSQLite(selected, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := New(selected, WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p, filepath.Join(root, ".weft", "daemon.db")
}

func noRootEscalationFiles(t *testing.T, path string) {
	t.Helper()
	for _, name := range []string{filepath.Dir(path), path, path + "-wal", path + "-shm", path + ".lock"} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatalf("read created %s: %v", name, err)
		}
	}
}

func TestRootEscalationColdHandlers(t *testing.T) {
	root, selected := initializedLazyStoreProject(t)
	p, err := New(selected, WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	assertCold := func() {
		t.Helper()
		entries, err := os.ReadDir(filepath.Dir(selected))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "config.json" {
			t.Fatalf("cold inbox changed project state: %v", entries)
		}
	}
	assertCold()
	for _, args := range []map[string]any{{"action": "list_escalations"}, {"action": "list_escalations", "task_id": "missing"}} {
		raw, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, args))
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != "{\"data\":[]}" {
			t.Fatalf("cold response: %s", raw)
		}
		assertCold()
	}
	_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "resolve_escalation", "escalation_id": "missing", "answer": "Proceed after inspection"}))
	requireEscalationCode(t, err, "NOT_FOUND")
	assertCold()
	if !strings.Contains(err.Error(), "not found in this project root") {
		t.Fatal(err)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	assertCold()
}

func requireEscalationCode(t *testing.T, err error, code string) {
	t.Helper()
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != code {
		t.Fatalf("error=%v, want %s", err, code)
	}
}

// requireEscalationError is requireEscalationCode for callers that inspect the
// protocol error further.
func requireEscalationError(t *testing.T, err error, code string) *ProtocolError {
	t.Helper()
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != code {
		t.Fatalf("error=%v, want %s", err, code)
	}
	return pe
}

func TestEscalationStoreOwnership(t *testing.T) {
	t.Run("rootless-nil", func(t *testing.T) {
		p, err := New(filepath.Join(t.TempDir(), "sdlc.db"), WithProjectRoot("  "), WithEscalationStore(nil))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = p.Close() }()
		if p.escStore != nil {
			t.Fatal("rootless capability configured")
		}
		// A complete resolve request reaches the capability precondition: the
		// validator only refuses a blank id, and this request has one, so the
		// missing escalation store — not validation — is what fails here.
		_, err = p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "resolve_escalation", "escalation_id": "esc-1", "answer": "yes"}))
		pe := requireEscalationError(t, err, "FAILED_PRECONDITION")
		if pe.Message != "escalation store unavailable: no project root or escalation store configured" {
			t.Fatal(pe.Message)
		}
	})
	t.Run("borrowed-override", func(t *testing.T) {
		root := t.TempDir()
		s, err := escalation.NewStore(filepath.Join(t.TempDir(), "daemon.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		p, err := New(filepath.Join(t.TempDir(), "sdlc.db"), WithProjectRoot(root), WithEscalationStore(s))
		if err != nil {
			t.Fatal(err)
		}
		if p.escStore != s {
			t.Fatal("override lost")
		}
		if err = p.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err = s.ListPendingEscalations(t.Context()); err != nil {
			t.Fatalf("closed borrowed store: %v", err)
		}
		noRootEscalationFiles(t, filepath.Join(root, ".weft", "daemon.db"))
	})
	t.Run("owned-close-even-on-main-error", func(t *testing.T) {
		root := t.TempDir()
		sentinel := errors.New("close main store")
		p, err := New("", WithProjectRoot(root), WithEscalationStore(nil), WithStore(escalationCloseFailure{err: sentinel}))
		if err != nil {
			t.Fatal(err)
		}
		provider, ok := p.escStore.(*escalation.LazyStore)
		if !ok {
			t.Fatalf("not lazy: %T", p.escStore)
		}
		if err = p.Close(); !errors.Is(err, sentinel) {
			t.Fatalf("close error lost: %v", err)
		}
		if _, err = provider.ListPendingEscalations(t.Context()); !errors.Is(err, escalation.ErrStoreClosed) {
			t.Fatalf("owned store not closed: %v", err)
		}
		noRootEscalationFiles(t, filepath.Join(root, ".weft", "daemon.db"))
	})
}

type escalationCloseFailure struct {
	storage.Store
	err error
}

func (s escalationCloseFailure) Close() error { return s.err }

func TestRootEscalationOpenErrorsAreNotEmpty(t *testing.T) {
	p, path := rootEscalationPlugin(t)
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "list_escalations"})); err == nil {
		t.Fatal("bad database reported as empty")
	}
}

func TestRootEscalationResolutionValidation(t *testing.T) {
	p, path := rootEscalationPlugin(t)
	for _, tt := range []struct{ name, id, answer, code string }{
		{"missing-id", "", "answer", "INVALID_PARAMS"},
		{"missing-answer", "missing", "", "INVALID_PARAMS"},
		// A whitespace-only answer is blank under the required-field contract, so
		// it is refused before the resolution gate ever runs (was GATE_BLOCKED).
		{"blank-answer", "missing", "   ", "INVALID_PARAMS"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := p.HandleRequest(t.Context(), "tasks", mustMarshal(t, map[string]any{"action": "resolve_escalation", "escalation_id": tt.id, "answer": tt.answer}))
			requireEscalationCode(t, err, tt.code)
			noRootEscalationFiles(t, path)
		})
	}
}

func TestColdEscalationInboxReturnsWhileDaemonWriterIsHeld(t *testing.T) {
	p, path := rootEscalationPlugin(t)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err = tx.ExecContext(t.Context(), "UPDATE decision_inbox SET question=question"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err = p.PendingEscalations(ctx, ""); err == nil || time.Since(start) > time.Second {
		t.Fatalf("contended cold read took %v, err=%v", time.Since(start), err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if rows, err := p.PendingEscalations(t.Context(), ""); err != nil || len(rows) != 0 {
		t.Fatalf("listing after release=%+v, %v", rows, err)
	}
}
