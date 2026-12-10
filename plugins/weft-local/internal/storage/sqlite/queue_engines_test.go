package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func enqueueEngineRow(t *testing.T, l *SQLiteTaskLeaser, id, engine string, priority int) {
	t.Helper()
	row := runQueueInput()
	row.TaskID = id
	row.Priority = priority
	raw, err := json.Marshal(map[string]any{"required_engine": engine, "task_spec": map[string]string{"prompt": "work"}})
	if err != nil {
		t.Fatal(err)
	}
	row.RawPayload = raw
	if err := l.Enqueue(t.Context(), row); err != nil {
		t.Fatal(err)
	}
}
func engineRowState(t *testing.T, s *SQLiteStore, id string) preparedRow {
	t.Helper()
	var r preparedRow
	if err := s.DB().QueryRowContext(t.Context(), `SELECT status,leased_by,leased_at,lease_expires_at,lease_generation,run_attempt FROM task_queue WHERE task_id=?`, id).Scan(&r.Status, &r.Owner, &r.At, &r.Expiry, &r.Generation, &r.Attempt); err != nil {
		t.Fatal(err)
	}
	return r
}
func engineAcquire(t *testing.T, l *SQLiteTaskLeaser, s *SQLiteStore, prepared bool) (*QueueLeaseRecord, error) {
	t.Helper()
	if !prepared {
		return l.LeaseTask(t.Context())
	}
	return l.LeaseTaskPrepared(t.Context(), s, func(context.Context, storage.Store, *QueueLeaseRecord) error { return nil })
}
func TestQueueEngineMatching(t *testing.T) {
	for _, prepared := range []bool{false, true} {
		for _, engines := range [][]string{{"pi"}, {"pi", "codex"}, {"codex", "pi"}} {
			t.Run(strings.Join(engines, "+")+map[bool]string{true: "/prepared", false: "/ordinary"}[prepared], func(t *testing.T) {
				s := newTestStore(t)
				s.DB().SetMaxOpenConns(1)
				l := NewSQLiteTaskLeaser(s.DB(), "worker", engines)
				enqueueEngineRow(t, l, "codex-row", "codex", 10)
				enqueueEngineRow(t, l, "pi-row", "pi", 0)
				before := engineRowState(t, s, "codex-row")
				want := "codex-row"
				if len(engines) == 1 {
					want = "pi-row"
				}
				rec, err := engineAcquire(t, l, s, prepared)
				if err != nil || rec.TaskID != want {
					t.Fatalf("inventory %v acquired %+v, %v; want %s", engines, rec, err, want)
				}
				if len(engines) == 1 {
					if after := engineRowState(t, s, "codex-row"); !reflect.DeepEqual(before, after) {
						t.Fatalf("incompatible row changed: before=%+v after=%+v", before, after)
					}
					if _, err := engineAcquire(t, l, s, prepared); !errors.Is(err, ErrQueueEmpty) {
						t.Fatalf("incompatible-only queue: %v", err)
					}
				} else {
					rec, err := engineAcquire(t, l, s, prepared)
					if err != nil || rec.TaskID != "pi-row" {
						t.Fatalf("both inventory failed second row: %+v %v", rec, err)
					}
				}
			})
		}
	}
}
func TestQueueEmptyEngineInventory(t *testing.T) {
	for _, engines := range [][]string{nil, {}, {"", " \t"}} {
		for _, prepared := range []bool{false, true} {
			t.Run(strings.Join(engines, "+")+map[bool]string{true: "/prepared", false: "/ordinary"}[prepared], func(t *testing.T) {
				s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
				seed := NewSQLiteTaskLeaser(s.DB(), "seed", []string{"pi"})
				enqueueEngineRow(t, seed, "work", "pi", 0)
				l := NewSQLiteTaskLeaser(s.DB(), "empty", engines)
				var logs bytes.Buffer
				l.logger = slog.New(slog.NewJSONHandler(&logs, nil))
				trace.Reset(nil)
				for range 2 {
					if _, err := engineAcquire(t, l, s, prepared); !errors.Is(err, ErrQueueEmpty) {
						t.Fatalf("empty inventory acquired work: %v", err)
					}
				}
				if len(trace.Statements()) != 0 {
					t.Fatalf("empty inventory performed SQL: %v", trace.Statements())
				}
				if strings.Count(logs.String(), `"reason":"worker_engines_empty"`) != 1 || !strings.Contains(logs.String(), `"worker_id":"empty"`) {
					t.Fatalf("missing/busy-loop empty-inventory diagnostic: %s", logs.String())
				}
				if _, err := seed.LeaseTask(t.Context()); err != nil {
					t.Fatalf("nonempty positive control: %v", err)
				}
			})
		}
	}
}
func TestQueueEnginePayloadInterpretation(t *testing.T) {
	for _, tc := range []struct {
		name, raw  string
		divergence bool
	}{
		{"normal_mismatch", `{"required_engine":"codex"}`, false},
		{"malformed", `{`, false}, {"numeric", `{"required_engine":1}`, false}, {"null", `{"required_engine":null}`, false},
		{"duplicate_forward", `{"required_engine":"pi","required_engine":"codex"}`, true},
		{"duplicate_reverse", `{"required_engine":"codex","required_engine":"pi"}`, true},
		{"case_divergence", `{"required_engine":"pi","REQUIRED_ENGINE":"codex"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaser(s.DB(), "worker", []string{"pi"})
			enqueueEngineRow(t, l, "external", "pi", 10)
			if _, err := s.DB().ExecContext(t.Context(), `UPDATE task_queue SET task_spec=? WHERE task_id='external'`, []byte(tc.raw)); err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			l.logger = slog.New(slog.NewJSONHandler(&logs, nil))
			before := engineRowState(t, s, "external")
			if _, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("external incompatible payload acquired or poisoned poll: %v", err)
			}
			if !reflect.DeepEqual(before, engineRowState(t, s, "external")) {
				t.Fatal("skipped payload changed admission")
			}
			divergent := strings.Contains(logs.String(), `"reason":"queue_engine_parser_divergence"`)
			if divergent != tc.divergence {
				t.Fatalf("parser divergence diagnostic=%t, want %t: %s", divergent, tc.divergence, logs.String())
			}
			enqueueEngineRow(t, l, "good", "pi", 0)
			rec, err := l.LeaseTask(t.Context())
			if err != nil || rec.TaskID != "good" {
				t.Fatalf("valid payload positive control: %+v %v", rec, err)
			}
		})
	}
}
func TestQueueEngineSnapshotAndExactNames(t *testing.T) {
	for _, engine := range []string{"pi", "Pi", " pi ", "alias", "pi'); --"} {
		t.Run(engine, func(t *testing.T) {
			s := newTestStore(t)
			input := []string{engine, engine, " "}
			l := NewSQLiteTaskLeaser(s.DB(), "worker", input)
			input[0] = "foreign"
			input[1] = "foreign"
			enqueueEngineRow(t, l, "foreign", "foreign", 100)
			enqueueEngineRow(t, l, "own", engine, 0)
			rec, err := l.LeaseTask(t.Context())
			if err != nil || rec.TaskID != "own" {
				t.Fatalf("exact immutable name %q: %+v %v", engine, rec, err)
			}
		})
	}
}
func TestQueueEngineRevalidatesAfterHint(t *testing.T) {
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	l := NewSQLiteTaskLeaser(s.DB(), "worker", []string{"pi"})
	enqueueEngineRow(t, l, "hint", "pi", 100)
	enqueueEngineRow(t, l, "current", "pi", 0)
	foreign, err := sql.Open("sqlite", s.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	foreign.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := foreign.Close(); err != nil {
			t.Error(err)
		}
	})
	var once sync.Once
	var changed error
	trace.Reset(func(ctx context.Context, q string) error {
		if q == "begin" {
			once.Do(func() {
				_, changed = foreign.ExecContext(ctx, `UPDATE task_queue SET task_spec=? WHERE task_id='hint'`, []byte(`{"required_engine":"codex"}`))
			})
		}
		return changed
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	rec, err := l.LeaseTask(ctx)
	if err != nil || rec.TaskID != "current" {
		t.Fatalf("transaction used stale engine hint: %+v %v", rec, err)
	}
	if r := engineRowState(t, s, "hint"); r.Status != "pending" || r.Attempt != 0 || r.Generation != 0 {
		t.Fatalf("stale hint changed allocation: %+v", r)
	}
}
func TestQueueEngineExpiredCandidate(t *testing.T) {
	s := newTestStore(t)
	old := NewSQLiteTaskLeaser(s.DB(), "old", []string{"codex"})
	old.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceProject)
	now := time.Now().UTC()
	old.now = func() time.Time { return now.Add(-time.Hour) }
	enqueueEngineRow(t, old, "expired", "codex", 100)
	if _, err := old.LeaseTask(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := engineRowState(t, s, "expired")
	pi := NewSQLiteTaskLeaser(s.DB(), "pi-worker", []string{"pi"})
	enqueueEngineRow(t, pi, "current", "pi", 0)
	rec, err := pi.LeaseTask(t.Context())
	if err != nil || rec.TaskID != "current" {
		t.Fatalf("expired mismatch acquired: %+v %v", rec, err)
	}
	if !reflect.DeepEqual(before, engineRowState(t, s, "expired")) {
		t.Fatal("expired incompatible row changed")
	}
	old.now = func() time.Time { return now }
	rec, err = old.LeaseTask(t.Context())
	if err != nil || rec.TaskID != "expired" {
		t.Fatalf("compatible recovery failed: %+v %v", rec, err)
	}
	after := engineRowState(t, s, "expired")
	if after.Generation != before.Generation+1 || after.Attempt != before.Attempt+1 {
		t.Fatal("recovery did not advance exact allocation")
	}
}

func TestQueueEngineLegacyDiagnostic(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "pi", []string{"pi"})
	enqueueEngineRow(t, l, "legacy", "codex", 10)
	if _, err := s.DB().ExecContext(t.Context(), `UPDATE task_queue SET admission_key='' WHERE task_id='legacy'`); err != nil {
		t.Fatal(err)
	}
	if _, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("unrelated legacy engine poisoned poll: %v", err)
	}
	codex := NewSQLiteTaskLeaser(s.DB(), "codex", []string{"codex"})
	var identity *RunIdentityRequiredError
	if _, err := codex.LeaseTask(t.Context()); !errors.As(err, &identity) {
		t.Fatalf("compatible legacy identity diagnostic lost: %v", err)
	}
	enqueueEngineRow(t, l, "current", "pi", 0)
	rec, err := l.LeaseTask(t.Context())
	if err != nil || rec.TaskID != "current" {
		t.Fatalf("compatible work blocked by unrelated legacy identity: %+v %v", rec, err)
	}
}
