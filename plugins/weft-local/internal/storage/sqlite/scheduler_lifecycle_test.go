package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func schedulerGrant(t *testing.T, s *SQLiteStore, task string, clock func() time.Time) (daemonproto.SchedulerAcquisition, time.Time) {
	t.Helper()
	a, expiry, err := s.GrantSchedulerAcquisition(t.Context(), task, s.projectRoot, "daemon", time.Minute, clock, func(tx storage.Store) error {
		return schedulerTestClaim(t.Context(), tx, task, "daemon", clock())
	})
	if err != nil {
		t.Fatal(err)
	}
	return a, expiry
}

// Shared low-level claim callback for owner/transaction tests. Registered-handler
// tests separately exercise the full service policy and audit pipeline.
func schedulerTestClaim(ctx context.Context, tx storage.Store, task, actor string, at time.Time) error {
	current, err := tx.GetTask(ctx, task)
	if err != nil {
		return err
	}
	status := model.TaskStatusClaimed
	var claimed *time.Time
	if actor == "" {
		status = model.TaskStatusTodo
	} else {
		claimed = &at
	}
	patch := sessionPatch(current, status)
	patch.claimedBy = &actor
	patch.claimedAt = &claimed
	_, err = tx.UpdateTaskLifecycle(ctx, task, patch)
	return err
}

func schedulerParams(t *testing.T, a daemonproto.SchedulerAcquisition, kind string) daemonproto.SchedulerLifecycleApplyParams {
	t.Helper()
	c := daemonproto.SchedulerLifecycleCommand{Kind: kind}
	if kind == "complete" {
		v := "finished"
		c.Summary = &v
	} else {
		n := 42
		v := "progress"
		c.Percentage = &n
		c.Notes = &v
	}
	d, err := daemonproto.SchedulerLifecycleCommandDigest(a, c)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: uuid.NewString(), CommandDigest: d, Command: c}
}
func schedulerProgress(ctx context.Context, task string) func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error {
	return func(tx storage.Store, _ *daemonproto.SchedulerLifecycleReceipt) error {
		_, err := tx.CreateTaskProgress(ctx, model.CreateTaskProgress{TaskID: task, Percentage: 42, Notes: "progress"})
		return err
	}
}
func schedulerFence(t *testing.T, err error) {
	t.Helper()
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("want acquisition fencing error, got %v", err)
	}
}
func TestSchedulerFencing_IndependentIdentity(t *testing.T) {
	for _, field := range []string{"token", "generation", "acquisition", "task", "root", "namespace"} {
		t.Run(field, func(t *testing.T) {
			s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
			task := sessionTask(t, s)
			now := time.Now().UTC()
			clock := func() time.Time { return now }
			a, _ := schedulerGrant(t, s, task.ID, clock)
			bad := a
			switch field {
			case "token":
				bad.Lease.Token = uuid.NewString()
			case "generation":
				bad.Lease.Generation = "2"
			case "acquisition":
				bad.AcquisitionID = uuid.NewString()
			case "task":
				bad.TaskID = "another-task"
			case "root":
				bad.RepoRoot = t.TempDir()
			case "namespace":
				bad.ProviderNamespace = "other-provider"
			}
			trace.Reset(nil)
			called := false
			_, err := s.ApplySchedulerLifecycle(t.Context(), schedulerParams(t, bad, "progress"), clock, func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error { called = true; return nil })
			if field == "namespace" {
				if err == nil {
					t.Fatal("foreign namespace admitted")
				}
			} else {
				schedulerFence(t, err)
			}
			if called {
				t.Fatal("invalid acquisition reached callback")
			}
			for _, q := range trace.Statements() {
				if strings.Contains(q, "from dispatch_lifecycle_receipts") {
					t.Fatal("invalid current acquisition reached receipt lookup")
				}
			}
			if _, err = s.ApplySchedulerLifecycle(t.Context(), schedulerParams(t, a, "progress"), clock, schedulerProgress(t.Context(), task.ID)); err != nil {
				t.Fatal("valid acquisition refused", err)
			}
		})
	}
}
func TestSchedulerFencing_ReceiptAtomicity(t *testing.T) {
	for _, point := range []string{"receipt", "phase", "commit"} {
		t.Run(point, func(t *testing.T) {
			s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
			task := sessionTask(t, s)
			now := time.Now().UTC()
			clock := func() time.Time { return now }
			a, _ := schedulerGrant(t, s, task.ID, clock)
			from, state := string(model.TaskStatusClaimed), string(model.TaskStatusInProgress)
			entry := daemonproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}
			digest, err := daemonproto.SchedulerLifecycleCommandDigest(a, entry)
			if err != nil {
				t.Fatal(err)
			}
			entryParams := daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: uuid.NewString(), CommandDigest: digest, Command: entry}
			_, err = s.ApplySchedulerLifecycle(t.Context(), entryParams, clock, func(tx storage.Store, r *daemonproto.SchedulerLifecycleReceipt) error {
				current, err := tx.GetTask(t.Context(), task.ID)
				if err != nil {
					return err
				}
				_, err = tx.UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(current, model.TaskStatusInProgress))
				r.State = &state
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			task = b5SQLiteTask(t, s, task.ID)
			p := schedulerParams(t, a, "complete")
			injected := errors.New("injected transaction failure")
			mutate := func(tx storage.Store, _ *daemonproto.SchedulerLifecycleReceipt) error {
				current, e := tx.GetTask(t.Context(), task.ID)
				if e != nil {
					return e
				}
				patch := sessionPatch(current, model.TaskStatusCompleted)
				actor := ""
				patch.claimedBy = &actor
				var cleared *time.Time
				patch.claimedAt = &cleared
				_, e = tx.UpdateTaskLifecycle(t.Context(), task.ID, patch)
				return e
			}
			trace.Reset(func(_ context.Context, q string) error {
				if point == "receipt" && strings.HasPrefix(q, "insert into dispatch_lifecycle_receipts") || point == "phase" && strings.HasPrefix(q, "update dispatch_lifecycle_handles set phase='settled'") || point == "commit" && q == "commit" {
					return injected
				}
				return nil
			})
			_, err = s.ApplySchedulerLifecycle(t.Context(), p, clock, mutate)
			if !errors.Is(err, injected) {
				t.Fatal("transaction fault was not returned", err)
			}
			trace.Reset(nil)
			current, err := s.GetTask(t.Context(), task.ID)
			if err != nil || current.Status != task.Status || !current.UpdatedAt.Equal(task.UpdatedAt) {
				t.Fatal("receipt failure committed terminal effect", current, err)
			}
			var n int
			if err = s.db.QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE authority_kind='task_execution' AND effect_slot='terminal'").Scan(&n); err != nil || n != 0 {
				t.Fatal("transaction failure left receipt", n, err)
			}
			first, err := s.ApplySchedulerLifecycle(t.Context(), p, clock, mutate)
			if err != nil {
				t.Fatal(err)
			}
			calls := 0
			again, err := s.ApplySchedulerLifecycle(t.Context(), p, clock, func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error { calls++; return nil })
			if err != nil || calls != 0 || first.Receipt != again.Receipt {
				t.Fatal("exact receipt replay repeated effect or changed receipt", calls, err)
			}
			if _, err = s.UpdateSchedulerAcquisition(t.Context(), a, daemonproto.MethodSchedulerAck, 0, clock, nil); err != nil {
				t.Fatal("settled receipt Ack refused", err)
			}
		})
	}
}
func TestSchedulerFencing_ExpiryClockAndReplay(t *testing.T) {
	for _, boundary := range []string{"before", "equal", "after"} {
		t.Run(boundary, func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			now := time.Now().UTC()
			clock := func() time.Time { return now }
			a, expiry := schedulerGrant(t, s, task.ID, clock)
			p := schedulerParams(t, a, "progress")
			if _, err := s.ApplySchedulerLifecycle(t.Context(), p, clock, schedulerProgress(t.Context(), task.ID)); err != nil {
				t.Fatal(err)
			}
			var sequence int
			var name, path string
			if err := s.db.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
				t.Fatal(err)
			}
			foreign, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := foreign.Close(); err != nil {
					t.Errorf("close foreign connection: %v", err)
				}
			})
			if _, err = foreign.Exec("PRAGMA busy_timeout=0"); err != nil {
				t.Fatal(err)
			}
			now = expiry
			switch boundary {
			case "before":
				now = expiry.Add(-time.Nanosecond)
			case "after":
				now = expiry.Add(time.Nanosecond)
			}
			samples := 0
			writerClock := func() time.Time {
				samples++
				if _, err := foreign.Exec("UPDATE tasks SET title=title WHERE 0"); err == nil {
					t.Error("provider clock sampled before writer reservation")
				}
				return now
			}
			_, err = s.ApplySchedulerLifecycle(t.Context(), p, writerClock, schedulerProgress(t.Context(), task.ID))
			if boundary == "before" {
				if err != nil {
					t.Fatal("live replay refused", err)
				}
			} else {
				schedulerFence(t, err)
			}
			if samples == 0 {
				t.Fatal("provider skipped its clock")
			}
			_, err = s.UpdateSchedulerAcquisition(t.Context(), a, daemonproto.MethodSchedulerExtend, time.Second, writerClock, nil)
			if boundary == "before" {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				schedulerFence(t, err)
			}
		})
	}
}
func TestSchedulerFencing_GenerationExhaustion(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	a, _ := schedulerGrant(t, s, task.ID, clock)
	if _, err := s.UpdateSchedulerAcquisition(t.Context(), a, daemonproto.MethodSchedulerNack, 0, clock, func(tx storage.Store) error {
		current, e := tx.GetTask(t.Context(), task.ID)
		if e != nil {
			return e
		}
		patch := sessionPatch(current, model.TaskStatusTodo)
		actor := ""
		patch.claimedBy = &actor
		var cleared *time.Time
		patch.claimedAt = &cleared
		_, e = tx.UpdateTaskLifecycle(t.Context(), task.ID, patch)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE dispatch_lifecycle_handles SET generation=? WHERE authority_kind='task_execution'", int64(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.GrantSchedulerAcquisition(t.Context(), task.ID, s.projectRoot, "daemon", time.Minute, clock, func(tx storage.Store) error {
		current, e := tx.GetTask(t.Context(), task.ID)
		if e != nil {
			return e
		}
		patch := sessionPatch(current, model.TaskStatusClaimed)
		actor := "daemon"
		patch.claimedBy = &actor
		nowPtr := &now
		patch.claimedAt = &nowPtr
		_, e = tx.UpdateTaskLifecycle(t.Context(), task.ID, patch)
		return e
	})
	if err == nil {
		t.Fatal("generation exhaustion wrapped or reset the retained head")
	}
	current, e := s.GetTask(t.Context(), task.ID)
	if e != nil || current.ClaimedBy != "" || current.Status != model.TaskStatusTodo {
		t.Fatal("generation exhaustion partially claimed task", current, e)
	}
}

func TestSchedulerFencing_PublicAdmissionBeforeCallback(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	_, expiry := schedulerGrant(t, s, task.ID, clock)
	for _, at := range []time.Time{now, expiry, expiry.Add(time.Hour)} {
		now = at
		called := false
		e := s.WithTaskLifecycleAdmission(t.Context(), task.ID, "progress", func(storage.Store) error { called = true; return nil })
		schedulerFence(t, e)
		if called {
			t.Fatal("unbound writer reached callback on a scheduler-owned head")
		}
	}
}
func TestSchedulerFencing_ProofScope(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	other := sessionTask(t, s)
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	a, _ := schedulerGrant(t, s, task.ID, clock)
	b, _ := schedulerGrant(t, s, other.ID, clock)
	for _, attack := range []string{"foreign_task", "terminal_from_progress", "session_from_progress"} {
		t.Run(attack, func(t *testing.T) {
			p := schedulerParams(t, a, "progress")
			refused := false
			_, e := s.ApplySchedulerLifecycle(t.Context(), p, clock, func(tx storage.Store, _ *daemonproto.SchedulerLifecycleReceipt) error {
				var err error
				switch attack {
				case "foreign_task":
					_, err = tx.CreateTaskProgress(t.Context(), model.CreateTaskProgress{TaskID: b.TaskID, Percentage: 99, Notes: "foreign"})
				case "terminal_from_progress":
					current, e := tx.GetTask(t.Context(), task.ID)
					if e != nil {
						return e
					}
					_, err = tx.UpdateTaskLifecycle(t.Context(), task.ID, sessionPatch(current, model.TaskStatusBlocked))
				case "session_from_progress":
					_, err = tx.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: task.ID, RepoRoot: s.projectRoot, AgentID: "foreign", ExecutionSource: "manual"})
				}
				if err == nil {
					t.Error("borrowed acquisition proof authorized another task/operation")
				}
				refused = err != nil
				return err
			})
			if e == nil || !refused {
				t.Fatal("proof scope attack was not refused", e)
			}
		})
	}
}

func TestSchedulerFencing_RestartReplayAndSuccessor(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	now := time.Now().UTC()
	clock := func() time.Time { return now }
	a, _ := schedulerGrant(t, s, task.ID, clock)
	p := schedulerParams(t, a, "progress")
	if _, e := s.ApplySchedulerLifecycle(t.Context(), p, clock, schedulerProgress(t.Context(), task.ID)); e != nil {
		t.Fatal(e)
	}
	var sequence int
	var name, path string
	if e := s.db.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); e != nil {
		t.Fatal(e)
	}
	root := s.projectRoot
	if e := s.Close(); e != nil {
		t.Fatal(e)
	}
	reopened, e := New(path, root, false)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	s = reopened
	calls := 0
	if _, e = s.ApplySchedulerLifecycle(t.Context(), p, clock, func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error { calls++; return nil }); e != nil || calls != 0 {
		t.Fatal("restart repeated acknowledged progress", calls, e)
	}
	if _, e = s.UpdateSchedulerAcquisition(t.Context(), a, daemonproto.MethodSchedulerNack, 0, clock, func(tx storage.Store) error {
		current, err := tx.GetTask(t.Context(), task.ID)
		if err != nil {
			return err
		}
		patch := sessionPatch(current, model.TaskStatusTodo)
		actor := ""
		patch.claimedBy = &actor
		var cleared *time.Time
		patch.claimedAt = &cleared
		_, err = tx.UpdateTaskLifecycle(t.Context(), task.ID, patch)
		return err
	}); e != nil {
		t.Fatal(e)
	}
	b, _ := schedulerGrant(t, s, task.ID, clock)
	if b.Lease.Generation != "2" || b.Lease.Token == a.Lease.Token {
		t.Fatal("restart reset acquisition high-water")
	}
	_, e = s.ApplySchedulerLifecycle(t.Context(), p, clock, func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error { calls++; return nil })
	schedulerFence(t, e)
	if calls != 0 {
		t.Fatal("stale acknowledged progress replay reached callback")
	}
}

func TestSchedulerFencing_WriterWaitExpiry(t *testing.T) {
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	task := sessionTask(t, s)
	now := time.Now().UTC()
	var clockMu sync.Mutex
	clock := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	a, expiry := schedulerGrant(t, s, task.ID, clock)
	var sequence int
	var name, path string
	if e := s.db.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); e != nil {
		t.Fatal(e)
	}
	foreign, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if err := foreign.Close(); err != nil {
			t.Errorf("close foreign connection: %v", err)
		}
	})
	held, e := foreign.BeginTx(t.Context(), nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		// The normal path explicitly commits; ErrTxDone confirms it is closed.
		if err := held.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("rollback held writer: %v", err)
		}
	})
	if _, e = held.Exec(`UPDATE tasks SET title=title WHERE 0`); e != nil {
		t.Fatal(e)
	}
	entered := make(chan struct{})
	var once sync.Once
	trace.Reset(func(_ context.Context, q string) error {
		if strings.HasPrefix(q, "update dispatch_session_reservations set updated_at=updated_at where 0") {
			once.Do(func() { close(entered) })
		}
		return nil
	})
	params := schedulerParams(t, a, "progress")
	called := false
	done := make(chan error, 1)
	go func() {
		_, err := s.ApplySchedulerLifecycle(t.Context(), params, clock, func(storage.Store, *daemonproto.SchedulerLifecycleReceipt) error { called = true; return nil })
		done <- err
	}()
	<-entered
	clockMu.Lock()
	now = expiry
	clockMu.Unlock()
	if e = held.Commit(); e != nil {
		t.Fatal(e)
	}
	schedulerFence(t, <-done)
	if called {
		t.Fatal("writer wait used pre-wait lease validity")
	}
}
