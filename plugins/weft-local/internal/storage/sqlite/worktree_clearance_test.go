package sqlite

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func clearanceRequest(t *testing.T, s *SQLiteStore, holdID, owner, task, path string, ttl time.Duration) WorktreeClearanceRequest {
	t.Helper()
	canonical, err := executor.CanonicalWorktreePath(path)
	if err != nil {
		t.Fatal(err)
	}
	return WorktreeClearanceRequest{
		HoldID:        holdID,
		Owner:         owner,
		TaskID:        task,
		RunID:         "run-" + task,
		WorkspacePath: canonical,
		RepoRoot:      s.projectRoot,
		TTL:           ttl,
	}
}

func clearanceRowCount(t *testing.T, s *SQLiteStore) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM worktree_clearance_holds`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func expireClearanceHold(t *testing.T, s *SQLiteStore, holdID string) {
	t.Helper()
	past := timefmt.Format(time.Now().Add(-time.Minute))
	if _, err := s.DB().Exec(`UPDATE worktree_clearance_holds SET expires_at=? WHERE hold_id=?`, past, holdID); err != nil {
		t.Fatal(err)
	}
}

func TestWorktreeClearanceBeginEndRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	req := clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)

	clear, reason, expiresAt, err := s.BeginWorktreeClearance(ctx, req)
	if err != nil {
		t.Fatalf("BeginWorktreeClearance: %v", err)
	}
	if !clear || reason != "" {
		t.Fatalf("begin clear=%v reason=%q, want clear", clear, reason)
	}
	if expiresAt.IsZero() || expiresAt.Before(time.Now()) {
		t.Fatalf("begin expiry = %v, want future", expiresAt)
	}
	if got := clearanceRowCount(t, s); got != 1 {
		t.Fatalf("hold rows = %d, want 1", got)
	}
	if err := s.EndWorktreeClearance(ctx, "hold-1", "owner-1"); err != nil {
		t.Fatalf("EndWorktreeClearance: %v", err)
	}
	if got := clearanceRowCount(t, s); got != 0 {
		t.Fatalf("hold rows after end = %d, want 0", got)
	}
	// Missing row is idempotent.
	if err := s.EndWorktreeClearance(ctx, "hold-1", "owner-1"); err != nil {
		t.Fatalf("idempotent EndWorktreeClearance: %v", err)
	}
}

func TestWorktreeClearanceLiveHoldUnderOtherID(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)); err != nil {
		t.Fatal(err)
	}
	clear, reason, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-2", "owner-2", "task-2", path, time.Minute))
	if err != nil {
		t.Fatalf("BeginWorktreeClearance: %v", err)
	}
	if clear || reason != "clearance-held" {
		t.Fatalf("begin clear=%v reason=%q, want clearance-held", clear, reason)
	}
	if got := clearanceRowCount(t, s); got != 1 {
		t.Fatalf("hold rows = %d, want 1", got)
	}
}

func TestWorktreeClearanceExpiredHoldTakenOver(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)); err != nil {
		t.Fatal(err)
	}
	expireClearanceHold(t, s, "hold-1")

	clear, reason, expiresAt, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-2", "owner-2", "task-2", path, time.Minute))
	if err != nil {
		t.Fatalf("BeginWorktreeClearance: %v", err)
	}
	if !clear || reason != "" {
		t.Fatalf("expired hold not taken over: clear=%v reason=%q", clear, reason)
	}
	if expiresAt.Before(time.Now()) {
		t.Fatalf("takeover expiry = %v, want future", expiresAt)
	}
	var holdID, owner string
	if err := s.DB().QueryRow(`SELECT hold_id, owner FROM worktree_clearance_holds WHERE workspace_path=?`, mustCanonical(t, path)).Scan(&holdID, &owner); err != nil {
		t.Fatal(err)
	}
	if holdID != "hold-2" || owner != "owner-2" {
		t.Fatalf("takeover row = %s/%s, want hold-2/owner-2", holdID, owner)
	}
	if got := clearanceRowCount(t, s); got != 1 {
		t.Fatalf("hold rows = %d, want 1", got)
	}
}

func TestWorktreeClearanceEndWrongOwner(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)); err != nil {
		t.Fatal(err)
	}
	err := s.EndWorktreeClearance(ctx, "hold-1", "other-owner")
	if !errors.Is(err, ErrWorktreeClearanceOwner) {
		t.Fatalf("EndWorktreeClearance wrong owner = %v, want ErrWorktreeClearanceOwner", err)
	}
	if got := clearanceRowCount(t, s); got != 1 {
		t.Fatalf("hold rows after refused end = %d, want 1", got)
	}
	// Unknown hold id remains idempotent.
	if err := s.EndWorktreeClearance(ctx, "unknown-hold", "owner-1"); err != nil {
		t.Fatalf("unknown EndWorktreeClearance: %v", err)
	}
}

func TestWorktreeClearanceRecoveryReferenceCheckpoint(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	canonical := mustCanonical(t, path)
	now := time.Now().Truncate(time.Second)
	cp := executor.GateCheckpoint{TaskID: "ref-task", LeaseToken: "token", WorkspacePath: canonical, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := NewSQLiteCheckpointStore(s.DB()).SaveCheckpoint(ctx, cp); err != nil {
		t.Fatal(err)
	}
	clear, reason, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "ref-task", path, time.Minute))
	if err != nil {
		t.Fatalf("BeginWorktreeClearance: %v", err)
	}
	if clear || reason != "recovery-reference" {
		t.Fatalf("begin clear=%v reason=%q, want recovery-reference", clear, reason)
	}
	if got := clearanceRowCount(t, s); got != 0 {
		t.Fatalf("hold rows written despite reference = %d, want 0", got)
	}
}

func TestWorktreeClearanceRecoveryReferencePendingEscalation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	canonical := mustCanonical(t, path)
	raw := fmt.Sprintf(`{"metadata":{"worktree_path":%q}}`, canonical)
	if _, err := s.DB().Exec(`INSERT INTO pending_escalations(pause_id,task_id,project_root,payload_version,event_json,created_at) VALUES('pause','ref-task',?,1,?,?)`, mustCanonical(t, t.TempDir()), raw, timefmt.Format(time.Now())); err != nil {
		t.Fatal(err)
	}
	clear, reason, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "ref-task", path, time.Minute))
	if err != nil {
		t.Fatalf("BeginWorktreeClearance: %v", err)
	}
	if clear || reason != "recovery-reference" {
		t.Fatalf("begin clear=%v reason=%q, want recovery-reference", clear, reason)
	}
	if got := clearanceRowCount(t, s); got != 0 {
		t.Fatalf("hold rows written despite reference = %d, want 0", got)
	}
}

func TestWorktreeClearanceTasklessBeginBlocksPathMatchingCheckpoint(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	canonical := mustCanonical(t, path)
	// A core-pool taskless run has no task id; begin must still take the hold.
	clear, reason, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "", path, time.Minute))
	if err != nil {
		t.Fatalf("taskless BeginWorktreeClearance: %v", err)
	}
	if !clear || reason != "" {
		t.Fatalf("taskless begin clear=%v reason=%q, want clear", clear, reason)
	}
	cpStore := NewSQLiteCheckpointStore(s.DB())
	now := time.Now().Truncate(time.Second)
	cp := executor.GateCheckpoint{TaskID: "any-task", LeaseToken: "token", WorkspacePath: canonical, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := cpStore.SaveCheckpoint(ctx, cp); !errors.Is(err, ErrWorktreeClearanceHeld) {
		t.Fatalf("SaveCheckpoint during taskless hold = %v, want ErrWorktreeClearanceHeld", err)
	}
}

func TestWorktreeClearanceForeignRepoRootRefused(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	req := clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)
	req.RepoRoot = t.TempDir()
	if _, _, _, err := s.BeginWorktreeClearance(ctx, req); !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("foreign repo root = %v, want ErrInvalid", err)
	}
	if got := clearanceRowCount(t, s); got != 0 {
		t.Fatalf("hold rows for foreign repo root = %d, want 0", got)
	}
}

func TestWorktreeClearanceValidation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	valid := clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)
	for name, mutate := range map[string]func(*WorktreeClearanceRequest){
		"empty hold id":   func(r *WorktreeClearanceRequest) { r.HoldID = "" },
		"empty owner":     func(r *WorktreeClearanceRequest) { r.Owner = "" },
		"empty run":       func(r *WorktreeClearanceRequest) { r.RunID = "" },
		"empty path":      func(r *WorktreeClearanceRequest) { r.WorkspacePath = "" },
		"empty repo root": func(r *WorktreeClearanceRequest) { r.RepoRoot = "" },
		"ttl too short":   func(r *WorktreeClearanceRequest) { r.TTL = 500 * time.Millisecond },
		"ttl too long":    func(r *WorktreeClearanceRequest) { r.TTL = 11 * time.Minute },
	} {
		t.Run(name, func(t *testing.T) {
			req := valid
			mutate(&req)
			if _, _, _, err := s.BeginWorktreeClearance(ctx, req); err == nil {
				t.Fatalf("invalid request accepted: %+v", req)
			}
		})
	}
}

func TestSaveCheckpointRefusesLiveClearanceHold(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)); err != nil {
		t.Fatal(err)
	}
	cpStore := NewSQLiteCheckpointStore(s.DB())
	now := time.Now().Truncate(time.Second)
	cp := executor.GateCheckpoint{TaskID: "task-1", LeaseToken: "token", WorkspacePath: path, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := cpStore.SaveCheckpoint(ctx, cp); !errors.Is(err, ErrWorktreeClearanceHeld) {
		t.Fatalf("SaveCheckpoint during live hold = %v, want ErrWorktreeClearanceHeld", err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM gate_checkpoints WHERE task_id='task-1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("checkpoint written during hold = %d rows, want 0", n)
	}
	// After End, the same save succeeds.
	if err := s.EndWorktreeClearance(ctx, "hold-1", "owner-1"); err != nil {
		t.Fatal(err)
	}
	if err := cpStore.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveCheckpoint after End: %v", err)
	}
}

func TestSaveCheckpointAllowsExpiredClearanceHold(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)); err != nil {
		t.Fatal(err)
	}
	expireClearanceHold(t, s, "hold-1")
	cpStore := NewSQLiteCheckpointStore(s.DB())
	now := time.Now().Truncate(time.Second)
	cp := executor.GateCheckpoint{TaskID: "task-1", LeaseToken: "token", WorkspacePath: path, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := cpStore.SaveCheckpoint(ctx, cp); err != nil {
		t.Fatalf("SaveCheckpoint with expired hold: %v", err)
	}
}

func TestInsertPendingEscalationRefusesLiveClearanceHold(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"metadata":{"worktree_path":%q}}`, path)
	pending := &storage.PendingEscalation{PauseID: "pause", TaskID: "task-1", ProjectRoot: t.TempDir(), PayloadVersion: 1, EventJSON: []byte(raw), CreatedAt: time.Now()}
	err := s.WithTx(ctx, func(scoped storage.Store) error {
		return scoped.(*txStore).insertPendingEscalation(ctx, pending)
	})
	if !errors.Is(err, ErrWorktreeClearanceHeld) {
		t.Fatalf("insertPendingEscalation during live hold = %v, want ErrWorktreeClearanceHeld", err)
	}
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM pending_escalations WHERE pause_id='pause'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("pending escalation written during hold = %d rows, want 0", n)
	}
	// After End, the same insert succeeds.
	if err := s.EndWorktreeClearance(ctx, "hold-1", "owner-1"); err != nil {
		t.Fatal(err)
	}
	if err := s.WithTx(ctx, func(scoped storage.Store) error {
		return scoped.(*txStore).insertPendingEscalation(ctx, pending)
	}); err != nil {
		t.Fatalf("insertPendingEscalation after End: %v", err)
	}
}

func TestInsertPendingEscalationAllowsExpiredClearanceHold(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "task-1", path, time.Minute)); err != nil {
		t.Fatal(err)
	}
	expireClearanceHold(t, s, "hold-1")
	raw := fmt.Sprintf(`{"metadata":{"worktree_path":%q}}`, path)
	pending := &storage.PendingEscalation{PauseID: "pause", TaskID: "task-1", ProjectRoot: t.TempDir(), PayloadVersion: 1, EventJSON: []byte(raw), CreatedAt: time.Now()}
	if err := s.WithTx(ctx, func(scoped storage.Store) error {
		return scoped.(*txStore).insertPendingEscalation(ctx, pending)
	}); err != nil {
		t.Fatalf("insertPendingEscalation with expired hold: %v", err)
	}
}

// A live hold is keyed on the path, but the recovery-reference scan also treats
// a path-less checkpoint for the held task as a reference. The refusal must
// honour the same task-keyed fallback or a reference can be written during a
// live hold.
func TestSaveCheckpointRefusesTaskKeyedClearanceHoldWithoutPath(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	heldPath := filepath.Join(t.TempDir(), "held-tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "held-task", heldPath, time.Minute)); err != nil {
		t.Fatal(err)
	}
	cpStore := NewSQLiteCheckpointStore(s.DB())
	now := time.Now().Truncate(time.Second)
	// Empty path, held task: refused by the task-keyed fallback.
	if err := cpStore.SaveCheckpoint(ctx, executor.GateCheckpoint{TaskID: "held-task", LeaseToken: "token", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}); !errors.Is(err, ErrWorktreeClearanceHeld) {
		t.Fatalf("empty-path checkpoint for held task = %v, want ErrWorktreeClearanceHeld", err)
	}
	// Same shape for a different task: admitted, because the live hold names
	// another task and the reference carries no path.
	if err := cpStore.SaveCheckpoint(ctx, executor.GateCheckpoint{TaskID: "other-task", LeaseToken: "token", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatalf("empty-path checkpoint for other task: %v", err)
	}
}

func TestInsertPendingEscalationRefusesTaskKeyedClearanceHoldWithoutPath(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	heldPath := filepath.Join(t.TempDir(), "held-tree")
	if _, _, _, err := s.BeginWorktreeClearance(ctx, clearanceRequest(t, s, "hold-1", "owner-1", "held-task", heldPath, time.Minute)); err != nil {
		t.Fatal(err)
	}
	insert := func(task, event string) error {
		pending := &storage.PendingEscalation{PauseID: "pause-" + task, TaskID: task, ProjectRoot: t.TempDir(), PayloadVersion: 1, EventJSON: []byte(event), CreatedAt: time.Now()}
		return s.WithTx(ctx, func(scoped storage.Store) error {
			return scoped.(*txStore).insertPendingEscalation(ctx, pending)
		})
	}
	// No worktree_path, held task: refused by the task-keyed fallback.
	if err := insert("held-task", `{"metadata":{}}`); !errors.Is(err, ErrWorktreeClearanceHeld) {
		t.Fatalf("no-path escalation for held task = %v, want ErrWorktreeClearanceHeld", err)
	}
	// Unparseable event_json is also a task-keyed reference.
	if err := insert("held-task", `not-json`); !errors.Is(err, ErrWorktreeClearanceHeld) {
		t.Fatalf("unparseable escalation for held task = %v, want ErrWorktreeClearanceHeld", err)
	}
	// Same shape for a different task: admitted.
	if err := insert("other-task", `{"metadata":{}}`); err != nil {
		t.Fatalf("no-path escalation for other task: %v", err)
	}
}

func mustCanonical(t *testing.T, path string) string {
	t.Helper()
	canonical, err := executor.CanonicalWorktreePath(path)
	if err != nil {
		t.Fatal(err)
	}
	return canonical
}
