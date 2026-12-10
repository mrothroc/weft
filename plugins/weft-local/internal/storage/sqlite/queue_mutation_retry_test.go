package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type mutationStoreFault struct {
	code int
}

func (e *mutationStoreFault) Error() string { return fmt.Sprintf("mutation store error %d", e.code) }
func (e *mutationStoreFault) Code() int     { return e.code }

func mutationStoreGrant(t *testing.T) (*SQLiteStore, *SQLiteTaskLeaser, *QueueLeaseRecord, *RenewalSQLTrace) {
	t.Helper()
	s, trace := NewRenewalTraceStoreForTest(t, t.TempDir())
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
	if err := l.Enqueue(t.Context(), runQueueInput()); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	trace.Reset(nil)
	return s, l, grant, trace
}

func TestMutationStoreRollbackOwnership(t *testing.T) {
	for _, code := range []int{5, 261, 11} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			s, l, grant, trace := mutationStoreGrant(t)
			fault := &mutationStoreFault{code: code}
			entered, published := 0, false
			err := l.WithLeaseMutation(renewalGrantContext(t.Context(), grant), s, false, func(ctx context.Context, tx storage.Store) error {
				entered++
				if !AfterCommit(tx, func() { published = true }) {
					t.Error("missing native transaction")
				}
				if _, e := tx.(*txStore).tx.ExecContext(ctx, "UPDATE task_queue SET priority=priority+1 WHERE id=?", grant.RowID); e != nil {
					return e
				}
				return fault
			})
			rollbacks := 0
			for _, q := range trace.Statements() {
				if q == "rollback" {
					rollbacks++
				}
				if q == "commit" {
					t.Error("failed body entered COMMIT")
				}
			}
			if !errors.Is(err, fault) || entered != 1 || rollbacks != 1 || published {
				t.Fatalf("handler-owned rollback must preserve cause and discard callbacks: entered=%d rollbacks=%d published=%t err=%v", entered, rollbacks, published, err)
			}
			var priority int
			if err = s.DB().QueryRowContext(t.Context(), "SELECT priority FROM task_queue WHERE id=?", grant.RowID).Scan(&priority); err != nil || priority != 0 {
				t.Errorf("handler rollback did not undo body: priority=%d err=%v", priority, err)
			}
		})
	}
}

func TestMutationStoreTrackingAfterRollback(t *testing.T) {
	for _, zeroRows := range []bool{false, true} {
		for _, code := range []int{5, 261} {
			t.Run(fmt.Sprintf("zero=%t/%d", zeroRows, code), func(t *testing.T) {
				s, l, grant, trace := mutationStoreGrant(t)
				fault := &mutationStoreFault{code: code}
				err := l.WithLeaseMutation(renewalGrantContext(t.Context(), grant), s, false, func(ctx context.Context, tx storage.Store) error {
					if zeroRows {
						if _, e := tx.(*txStore).tx.ExecContext(ctx, "UPDATE task_queue SET status='failed' WHERE id=?", grant.RowID); e != nil {
							return e
						}
					}
					e := l.UpdateStatus(ctx, grant.RowID, "completed")
					if !zeroRows && e != nil || zeroRows && !errors.Is(e, ErrQueueLeaseExpired) {
						return fmt.Errorf("status update control: %w", e)
					}
					return fault
				})
				trace.Reset(nil)
				if !errors.Is(err, fault) {
					t.Fatal("late fault not witnessed", err)
				}
				l.mu.Lock()
				generation, tracked := l.activeRows[grant.RowID]
				l.mu.Unlock()
				if !tracked || generation != grant.LeaseGeneration {
					t.Error("rolled-back terminal update must preserve activeRows generation")
				}
				var status string
				if err = s.DB().QueryRowContext(t.Context(), "SELECT status FROM task_queue WHERE id=?", grant.RowID).Scan(&status); err != nil || status != "leased" {
					t.Errorf("rolled-back queue must remain leased: %s %v", status, err)
				}
			})
		}
	}
}

func TestMutationStoreTrackingCommitControls(t *testing.T) {
	for _, mode := range []string{"ambient", "non-ambient", "successor"} {
		t.Run(mode, func(t *testing.T) {
			s, l, grant, _ := mutationStoreGrant(t)
			ctx := renewalGrantContext(t.Context(), grant)
			var err error
			if mode == "non-ambient" {
				err = l.UpdateStatus(ctx, grant.RowID, "completed")
			} else {
				err = l.WithLeaseMutation(ctx, s, false, func(ctx context.Context, _ storage.Store) error {
					if e := l.UpdateStatus(ctx, grant.RowID, "completed"); e != nil {
						return e
					}
					if mode == "successor" {
						l.mu.Lock()
						l.activeRows[grant.RowID] = "2"
						l.mu.Unlock()
					}
					return nil
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			l.mu.Lock()
			generation, tracked := l.activeRows[grant.RowID]
			l.mu.Unlock()
			if mode == "successor" {
				if !tracked || generation != "2" {
					t.Error("old commit callback must preserve successor tracking")
				}
			} else if tracked {
				t.Error("successful terminal commit must remove original tracking")
			}
		})
	}
}

func TestMutationStoreCancellationOwnerReturnsUnjoined(t *testing.T) {
	s, _, grant, trace := mutationStoreGrant(t)
	bodyEntered, bodyRelease := make(chan struct{}), make(chan struct{})
	rollbackEntered, rollbackRelease := make(chan struct{}), make(chan struct{})
	var bodyOnce, rollbackOnce sync.Once
	releaseBody := func() { bodyOnce.Do(func() { close(bodyRelease) }) }
	releaseRollback := func() { rollbackOnce.Do(func() { close(rollbackRelease) }) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	trace.Reset(func(_ context.Context, q string) error {
		if q == "rollback" {
			close(rollbackEntered)
			<-rollbackRelease
		}
		return nil
	})
	done, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		done <- s.WithTx(ctx, func(tx storage.Store) error {
			if _, err := tx.(*txStore).tx.ExecContext(ctx, "UPDATE task_queue SET priority=priority+1 WHERE id=?", grant.RowID); err != nil {
				return err
			}
			close(bodyEntered)
			<-bodyRelease
			return nil
		})
	}()
	defer func() {
		cancel()
		releaseBody()
		releaseRollback()
		<-finished
		trace.Reset(nil)
		joinCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		conn, err := s.DB().Conn(joinCtx)
		if err != nil {
			t.Error("test could not join its rollback owner", err)
			return
		}
		if err = conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-bodyEntered:
	case err := <-done:
		t.Fatal("body did not reach cancellation barrier", err)
	case <-time.After(3 * time.Second):
		t.Fatal("body entry timed out")
	}
	cancel()
	select {
	case <-rollbackEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("background cancellation owner did not enter rollback")
	}
	releaseBody()
	select {
	case err := <-done:
		if err == nil {
			t.Error("canceled mutation must not acknowledge")
		}
	case <-time.After(time.Second):
		releaseRollback()
		<-done
		t.Fatal("request must return before background rollback is released")
	}
	for _, q := range trace.Statements() {
		if strings.EqualFold(q, "commit") {
			t.Error("canceled body entered native COMMIT")
		}
	}
}

func TestMutationStoreDeadlineDuringCommit(t *testing.T) {
	s, _, grant, trace := mutationStoreGrant(t)
	ctx, cancel := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancel()
	commitEntered, published := false, false
	trace.Reset(func(_ context.Context, q string) error {
		if q == "commit" {
			commitEntered = true
			<-ctx.Done()
			// The existing trace mode rolls back its injected COMMIT failure.
			// This proves no replay/publication, not native settlement.
			return ctx.Err()
		}
		return nil
	})
	err := s.WithTx(ctx, func(tx storage.Store) error {
		if !AfterCommit(tx, func() { published = true }) {
			t.Error("missing native transaction")
		}
		_, e := tx.(*txStore).tx.ExecContext(ctx, "UPDATE task_queue SET priority=priority+1 WHERE id=?", grant.RowID)
		return e
	})
	statements := trace.Statements()
	trace.Reset(nil)
	if !commitEntered || !errors.Is(err, context.DeadlineExceeded) || published {
		t.Errorf("COMMIT deadline fault must refuse acknowledgment/publication: entered=%t published=%t err=%v", commitEntered, published, err)
	}
	var priority int
	if e := s.DB().QueryRowContext(t.Context(), "SELECT priority FROM task_queue WHERE id=?", grant.RowID).Scan(&priority); e != nil || priority != 0 {
		t.Errorf("failed COMMIT fixture changed body data: priority=%d err=%v", priority, e)
	}
	begins := 0
	for _, q := range statements {
		if q == "begin" {
			begins++
		}
	}
	if begins != 1 {
		t.Error("deadline during COMMIT must never replay")
	}
}

type mutationCauseCycle struct{}

func (e *mutationCauseCycle) Error() string { return "cyclic cause" }
func (e *mutationCauseCycle) Unwrap() error { return e }

type mutationCodedWrapper struct {
	code  int
	cause error
}

func (e mutationCodedWrapper) Error() string { return "coded wrapper" }
func (e mutationCodedWrapper) Code() int     { return e.code }
func (e mutationCodedWrapper) Unwrap() error { return e.cause }

func TestMutationBusyCauseTree(t *testing.T) {
	busy, recovery, permanent := &mutationStoreFault{5}, &mutationStoreFault{261}, &mutationStoreFault{11}
	for _, tc := range []struct {
		name  string
		cause error
		want  bool
	}{
		{"busy", busy, true},
		{"recovery", recovery, true},
		{"wrapped", fmt.Errorf("store: %w", recovery), true},
		{"both-busy", errors.Join(busy, recovery), true},
		{"permanent-first", errors.Join(permanent, busy), false},
		{"permanent-last", errors.Join(busy, permanent), false},
		{"locked", &mutationStoreFault{6}, false},
		{"snapshot", &mutationStoreFault{517}, false},
		{"message", errors.New("database is locked (5) (SQLITE_BUSY)"), false},
		{"cancel", errors.Join(busy, context.Canceled), false},
		{"deadline", errors.Join(context.DeadlineExceeded, recovery), false},
		{"definite-loss", &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}, Err: busy}, false},
		{"permanent-wrapper", mutationCodedWrapper{11, busy}, false},
		{"busy-wrapper-permanent-child", mutationCodedWrapper{5, permanent}, false},
		{"unknown", errors.New("unknown cause"), false},
		{"nil", nil, false},
		{"typed-nil", (*mutationStoreFault)(nil), false},
		{"cycle", &mutationCauseCycle{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MutationBusyCause(tc.cause); got != tc.want {
				t.Fatalf("mutation retry must inspect every numeric and causal guard: got %t want %t", got, tc.want)
			}
		})
	}
}

func TestMutationAttemptProof(t *testing.T) {
	busy := &mutationStoreFault{261}
	for _, tc := range []struct {
		name       string
		change     func(*MutationAttempt)
		replayBody bool
		canceled   bool
		want       bool
		assertion  string
	}{
		{"body", func(*MutationAttempt) {}, true, false, true, "certified pre-COMMIT busy must allow replay"},
		{"begin", func(a *MutationAttempt) { a.begun, a.rollbackSeen = false, false }, false, false, true, "certified pre-COMMIT busy must allow replay"},
		{"unobserved", func(a *MutationAttempt) { a.begins = 0 }, true, false, false, "unknown transaction ownership must veto replay"},
		{"multiple", func(a *MutationAttempt) { a.begins = 2 }, true, false, false, "unknown transaction ownership must veto replay"},
		{"commit", func(a *MutationAttempt) { a.commitEntered = true }, true, false, false, "COMMIT entry must veto replay"},
		{"no-rollback", func(a *MutationAttempt) { a.rollbackSeen = false }, true, false, false, "unproven rollback must veto replay"},
		{"rollback-error", func(a *MutationAttempt) { a.rollbackErr = busy }, true, false, false, "unproven rollback must veto replay"},
		{"tx-done", func(a *MutationAttempt) { a.rollbackErr = sql.ErrTxDone }, true, false, false, "unproven rollback must veto replay"},
		{"entered-effect", func(a *MutationAttempt) { a.EnterCallback() }, false, false, false, "entered effect must veto callback replay"},
		{"entered-progress", func(a *MutationAttempt) { a.EnterCallback() }, true, false, true, "certified pre-COMMIT busy must allow replay"},
		{"fence-refusal", func(a *MutationAttempt) { a.fenceRefused = true }, true, false, false, "definite fence refusal must veto replay"},
		{"permanent", func(a *MutationAttempt) { a.cause = &mutationStoreFault{11} }, true, false, false, "permanent cause must veto replay"},
		{"nil-cause", func(a *MutationAttempt) { a.cause = nil }, true, false, false, "unknown transaction outcome must veto replay"},
		{"canceled", func(*MutationAttempt) {}, true, true, false, "cancellation must veto replay"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &MutationAttempt{begins: 1, begun: true, rollbackSeen: true, cause: busy}
			tc.change(a)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			if got := a.Replayable(ctx, tc.replayBody, a.Cause()); got != tc.want {
				t.Fatalf("%s: got replay=%t want %t", tc.assertion, got, tc.want)
			}
		})
	}
}

func TestMutationAttemptNativeObservation(t *testing.T) {
	for _, phase := range []string{"begin", "body", "commit"} {
		t.Run(phase, func(t *testing.T) {
			s, l, grant, trace := mutationStoreGrant(t)
			fault := &mutationStoreFault{261}
			ctx, a := WithMutationAttempt(renewalGrantContext(t.Context(), grant))
			trace.Reset(func(_ context.Context, q string) error {
				if q == phase {
					return fault
				}
				return nil
			})
			callbacks := 0
			err := l.WithLeaseMutation(ctx, s, false, func(context.Context, storage.Store) error {
				callbacks++
				a.EnterCallback()
				if phase == "body" {
					return fault
				}
				return nil
			})
			trace.Reset(nil)
			if !errors.Is(err, fault) || !errors.Is(a.Cause(), fault) || a.begins != 1 {
				t.Fatal("attempt facts must retain the observed native failure", err)
			}
			if phase == "begin" {
				if callbacks != 0 || a.begun || a.rollbackSeen {
					t.Error("BEGIN faults must not invent callback or rollback ownership")
				}
			} else if callbacks != 1 || !a.begun || !a.rollbackSeen {
				t.Error("attempt facts must observe the existing transaction lifecycle")
			}
			if got := a.Replayable(ctx, true, a.Cause()); got != (phase != "commit") {
				t.Errorf("native phase must control replay eligibility: phase=%s replay=%t", phase, got)
			}
		})
	}
}
