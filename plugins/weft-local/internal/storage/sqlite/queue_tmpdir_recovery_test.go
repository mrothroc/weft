package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestHoldWorkspaceRecovery(t *testing.T) {
	const reason = "tmpdir_uncovered_changes"
	for _, kind := range []string{daemonproto.ExternalEffectWorkspaceTmpdir, daemonproto.ExternalEffectWorkspaceManaged, daemonproto.ExternalEffectWorkspaceProject} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			s := newTestStore(t)
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", s.projectRoot, []string{"engine"})
			l.ConfigureExternalEffectWorkspaceKind(kind)
			l.ConfigureExternalEffectRuntimeLocator(filepath.Join(t.TempDir(), "allocations"))
			if err := l.ConfigureProcessDrainPolicy("weft-local", 1); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			input := runQueueInput()
			task := enterCheckedSQLiteWork(t, s, sessionTask(t, s))
			input.TaskID, input.ProjectRoot = task.ID, s.projectRoot
			if err := l.Enqueue(ctx, input); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(WithProcessRecoverySelection(ctx, recoveryTestHost()))
			if err != nil {
				t.Fatal(err)
			}
			ref := grant.Run.Lease
			bound := executor.WithLeaseBinding(ctx, executor.LeaseBinding{TaskID: task.ID, ExecutionID: "execution", Lease: ref, Run: grant.Run})
			// A tmpdir worker reports the allocation acquisition recorded.
			locator := filepath.Join(t.TempDir(), "allocation")
			if kind == daemonproto.ExternalEffectWorkspaceTmpdir {
				if err := s.DB().QueryRowContext(ctx, `SELECT external_effect_recovery_runtime_locator FROM task_queue WHERE id=?`, ref.Token).Scan(&locator); err != nil {
					t.Fatal(err)
				}
			}
			type outcome struct {
				status, owner, state  string
				reason, saved, expiry sql.NullString
				generation, histories int64
			}
			read := func() outcome {
				t.Helper()
				var got outcome
				if err := s.DB().QueryRowContext(ctx, `SELECT status, leased_by, external_effect_recovery_state,
					external_effect_recovery_reason, external_effect_recovery_grant, lease_expires_at, lease_generation
					FROM task_queue WHERE id=?`, ref.Token).Scan(&got.status, &got.owner, &got.state,
					&got.reason, &got.saved, &got.expiry, &got.generation); err != nil {
					t.Fatal(err)
				}
				entries, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task.ID})
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if entry.Reason == "external-effect recovery: "+reason {
						got.histories++
					}
				}
				return got
			}
			before := read()
			assertRefused := func(ref executor.LeaseRef, reason string, want outcome) {
				t.Helper()
				if err := l.HoldWorkspaceRecovery(bound, ref, reason, locator); !errors.Is(err, executor.ErrLeaseLost) {
					t.Fatalf("hold should return typed lease loss, got %v", err)
				}
				if got := read(); got != want {
					t.Fatalf("refused hold changed the row or history: got %+v, want %+v", got, want)
				}
			}
			if kind != daemonproto.ExternalEffectWorkspaceTmpdir {
				assertRefused(ref, reason, before)
				return
			}
			wrong := executor.LeaseRef{Token: ref.Token, Generation: strconv.FormatInt(before.generation+1, 10)}
			assertRefused(wrong, reason, before)
			if err := l.HoldWorkspaceRecovery(bound, ref, reason, locator); err != nil {
				t.Fatal(err)
			}
			held := read()
			if held.status != "leased" || held.owner != before.owner || held.state != "held" || held.reason.String != reason ||
				held.generation != before.generation+1 || held.histories != before.histories+1 || held.expiry != before.expiry {
				t.Fatalf("unexpected hold: before=%+v after=%+v", before, held)
			}
			var original effectRetiredGrant
			if err := json.Unmarshal([]byte(held.saved.String), &original); err != nil {
				t.Fatal(err)
			}
			if original.QueueID != ref.Token || original.Generation != before.generation || original.RunID != grant.Run.RunID ||
				original.RuntimeLocator == nil || *original.RuntimeLocator != locator || original.WorkspaceKind == nil || *original.WorkspaceKind != kind {
				t.Fatalf("unexpected original grant: %+v", original)
			}
			if err := l.HoldWorkspaceRecovery(bound, ref, reason, locator); err != nil {
				t.Fatalf("replay refused: %v", err)
			}
			if got := read(); got != held {
				t.Fatalf("replay changed the row or history: got %+v, want %+v", got, held)
			}
			assertRefused(ref, "different_reason", held)
			assertRefused(wrong, reason, held)
			stored, err := s.GetTask(ctx, task.ID)
			if err != nil || stored.Status != task.Status || !stored.UpdatedAt.Equal(task.UpdatedAt) {
				t.Fatalf("workspace hold changed task: got %+v, want %+v, err=%v", stored, task, err)
			}
			holds, err := s.ListWorkspaceRecoveryHolds(ctx, s.projectRoot)
			if err != nil || len(holds) != 1 || holds[0].Reason != reason || holds[0].RuntimeLocator != locator || holds[0].LeaseGeneration != ref.Generation {
				t.Fatalf("unexpected workspace recovery listing: %+v, err=%v", holds, err)
			}
			now = now.Add(time.Minute)
			processHolds, err := s.ListProcessHolds(ctx)
			if err != nil || len(processHolds) != 1 || processHolds[0].Lease != ref || processHolds[0].RetirementGeneration != wrong.Generation {
				t.Fatalf("original process debt lost its fence: %+v, err=%v", processHolds, err)
			}
			released, err := releaseProcessTest(t, s, releaseIntent(processHolds[0].ID), "uid:123", nil)
			if err != nil || released.Audit.QueueEffect != "still_held" {
				t.Fatalf("audited release did not preserve workspace hold: %+v, err=%v", released, err)
			}
			other := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "another-worker", s.projectRoot, []string{"engine"})
			if err := other.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			if next, err := other.LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("expired held row reached admission: %+v, err=%v", next, err)
			}
			if got := read(); got != held {
				t.Fatalf("release or admission changed the held row: got %+v, want %+v", got, held)
			}
		})
	}
}
