package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestEmptyAdmissionPollDoesNotWrite(t *testing.T) {
	for _, operation := range []string{"admission", "poll"} {
		t.Run(operation, func(t *testing.T) {
			store, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
			leaser := NewSQLiteTaskLeaser(store.DB(), "holder", []string{"codex", "engine"})
			trace.Reset(nil)
			var err error
			if operation == "poll" {
				_, err = leaser.LeaseTask(t.Context())
			} else {
				_, err = leaser.acquirePrepared(t.Context(), nil, nil)
			}
			if !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("empty poll: %v", err)
			}
			for _, statement := range trace.Statements() {
				if !strings.HasPrefix(statement, "select ") {
					t.Fatalf("empty %s must use only SELECTs, without reserving a writer or transaction: %s", operation, statement)
				}
			}
		})
	}
}

func TestConcurrentAdmissionPollAllocatesOneAttempt(t *testing.T) {
	store, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	input := runQueueInput()
	leaser := NewSQLiteTaskLeaser(store.DB(), "seed", []string{"codex", "engine"})
	if err := leaser.Enqueue(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	second := sql.OpenDB(renewalTraceConnector{native: store.db.Driver(), path: store.dbPath, trace: trace})
	second.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := second.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := second.ExecContext(t.Context(), "PRAGMA busy_timeout=5000"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// Each poller has its own connection to the same migrated database. Force
	// both to reach BEGIN, after their read-only hints, before either can reserve
	// the writer. SQLite, not just the single-connection pool, must fence them.
	ready := make(chan struct{})
	var entering atomic.Int32
	trace.Reset(func(ctx context.Context, query string) error {
		if query == "begin" {
			if entering.Add(1) == 2 {
				close(ready)
			}
			select {
			case <-ready:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	start := make(chan struct{})
	type result struct {
		grant *QueueLeaseRecord
		err   error
	}
	results := make(chan result, 2)
	for index, id := range []string{"first", "second"} {
		go func() {
			<-start
			db := store.DB()
			if index == 1 {
				db = second
			}
			l := NewSQLiteTaskLeaser(db, id, []string{"codex", "engine"})
			grant, err := l.LeaseTask(ctx)
			results <- result{grant, err}
		}()
	}
	close(start)
	grants, empty := 0, 0
	for range 2 {
		result := <-results
		switch {
		case result.err == nil:
			grants++
			if result.grant == nil || result.grant.Run.Attempt != 1 || result.grant.LeaseGeneration != "1" {
				t.Fatalf("first concurrent grant must be attempt 1: %+v", result.grant)
			}
		case errors.Is(result.err, ErrQueueEmpty):
			empty++
		default:
			t.Fatalf("concurrent grant refused unexpectedly: %v", result.err)
		}
	}
	if grants != 1 || empty != 1 {
		t.Fatalf("grants=%d empty=%d, want one of each", grants, empty)
	}
	var attempt, generation int
	if err := store.DB().QueryRowContext(t.Context(), "SELECT run_attempt,lease_generation FROM task_queue WHERE admission_key=?", input.AdmissionKey).Scan(&attempt, &generation); err != nil {
		t.Fatal(err)
	}
	if attempt != 1 || generation != 1 {
		t.Fatalf("concurrent loser incremented attempt or generation: %d / %d", attempt, generation)
	}
}

func TestAdmissionRefusalDoesNotOpenTransaction(t *testing.T) {
	for _, change := range []struct {
		name, sql string
		legacy    bool
	}{
		{"invalid_payload", `UPDATE task_queue SET task_spec='{"required_engine":""}'`, false},
		{"generation_fence", `UPDATE task_queue SET lease_generation=9223372036854775807`, false},
		{"root", `UPDATE task_queue SET project_root='other-root'`, false},
		{"legacy", `UPDATE task_queue SET admission_key=NULL,admission_digest=NULL,run_id=NULL,dispatched_at=NULL,placement=NULL,predecessor_run_id=NULL,run_attempt=NULL`, true},
	} {
		t.Run(change.name, func(t *testing.T) {
			root := t.TempDir()
			store, trace := NewRenewalTraceStoreForTest(t, root)
			l := NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "holder", root, []string{"codex", "engine"})
			if err := l.Enqueue(t.Context(), runQueueInput()); err != nil {
				t.Fatal(err)
			}
			if _, err := store.DB().ExecContext(t.Context(), change.sql); err != nil {
				t.Fatal(err)
			}
			trace.Reset(nil)
			_, err := l.acquirePrepared(t.Context(), nil, nil)
			var identity *RunIdentityRequiredError
			if change.legacy {
				if !errors.As(err, &identity) || identity.LeaseID == "" || !strings.Contains(identity.Error(), "new dispatch") {
					t.Fatalf("legacy refusal lost row or remedy: %v", err)
				}
			} else if !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("invalid candidate: %v", err)
			}
			for _, sql := range trace.Statements() {
				if !strings.HasPrefix(sql, "select ") {
					t.Fatalf("refused candidate reserved a transaction: %s", sql)
				}
			}
			var attempt *int
			if err := store.DB().QueryRowContext(context.Background(), "SELECT run_attempt FROM task_queue").Scan(&attempt); err != nil {
				t.Fatal(err)
			}
			if change.legacy {
				if attempt != nil {
					t.Fatalf("legacy attempt became %v", *attempt)
				}
			} else if attempt == nil || *attempt != 0 {
				t.Fatalf("refusal allocated attempt: %v", attempt)
			}
		})
	}
}

func TestAdmissionRevalidatesHintBeforeGrant(t *testing.T) {
	for _, change := range []struct {
		name, sql string
		legacy    bool
		attempt   int64
	}{
		{"root", `UPDATE task_queue SET project_root='other-root'`, false, 0},
		{"task_state", `UPDATE tasks SET status='completed',completed_at=datetime('now'),claimed_by='',claimed_at=NULL`, false, 0},
		{"queue_state", `UPDATE task_queue SET status='completed'`, false, 0},
		{"generation_fence", `UPDATE task_queue SET lease_generation=9223372036854775807`, false, 0},
		{"attempt_fence", `UPDATE task_queue SET run_attempt=9223372036854775807`, false, math.MaxInt64},
		{"typed_payload", `UPDATE task_queue SET task_spec='{"required_engine":""}'`, false, 0},
		{"typed_admission", `UPDATE task_queue SET dispatched_at='invalid'`, false, 0},
		{"legacy", `UPDATE task_queue SET admission_key=NULL,admission_digest=NULL,run_id=NULL,dispatched_at=NULL,placement=NULL,predecessor_run_id=NULL,run_attempt=NULL`, true, 0},
	} {
		t.Run(change.name, func(t *testing.T) {
			root := t.TempDir()
			store, trace := NewRenewalTraceStoreForTest(t, root)
			input := runQueueInput()
			input.TaskID = seedReapTask(t, store, model.TaskStatusTodo, "")
			l := NewSQLiteTaskLeaserWithProjectRoot(store.DB(), "holder", root, []string{"codex", "engine"})
			if err := l.Enqueue(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			outside, err := sql.Open("sqlite", store.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := outside.Close(); err != nil {
					t.Error(err)
				}
			})
			changed := false
			trace.Reset(func(ctx context.Context, query string) error {
				if query == "begin" {
					changed = true
					_, err := outside.ExecContext(ctx, change.sql)
					return err
				}
				return nil
			})
			_, err = l.acquirePrepared(t.Context(), nil, nil)
			if !changed {
				t.Fatal("control did not reach the gap after the read-only hint")
			}
			var identity *RunIdentityRequiredError
			if change.legacy {
				if !errors.As(err, &identity) || identity.LeaseID == "" || !strings.Contains(err.Error(), "new dispatch") {
					t.Fatalf("changed legacy row lost diagnosis: %v", err)
				}
			} else if !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("changed candidate was not refused: %v", err)
			}
			var attempt sql.NullInt64
			if err := store.DB().QueryRowContext(t.Context(), "SELECT run_attempt FROM task_queue").Scan(&attempt); err != nil {
				t.Fatal(err)
			}
			if change.legacy {
				if attempt.Valid {
					t.Fatalf("legacy attempt allocated: %v", attempt)
				}
			} else if !attempt.Valid || attempt.Int64 != change.attempt {
				t.Fatalf("changed candidate allocated an attempt: %v", attempt)
			}
		})
	}
}
