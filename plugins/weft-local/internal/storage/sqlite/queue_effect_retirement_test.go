package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestEffectRetirementSurvivesReopen(t *testing.T) {
	// The store canonicalizes the queue root, so the fixture root is resolved
	// once; on macOS t.TempDir() is under the /var alias of /private/var.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "queue.db")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	newLeaser := func(s *SQLiteStore) *SQLiteTaskLeaser {
		l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "original", root, []string{"engine"})
		if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
			t.Fatal(err)
		}
		return l
	}
	leaser := newLeaser(s)
	leaser.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
	ctx := t.Context()
	if err := leaser.Enqueue(ctx, QueueTaskRecord{
		AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), ProjectRoot: root,
		TaskID: "task", RawPayload: []byte(`{"task_spec":{"title":"work"},"required_engine":"engine"}`),
	}); err != nil {
		t.Fatal(err)
	}
	host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	grant, err := leaser.LeaseTask(WithProcessRecoverySelection(ctx, host))
	if err != nil {
		t.Fatal(err)
	}
	generation, err := strconv.ParseInt(grant.LeaseGeneration, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
	expiry := timefmt.Format(now.Add(time.Minute))
	type retirementOwner interface {
		retireExpiredEffectGrant(context.Context, executor.LeaseRef, string, string) (bool, error)
	}
	retire := func(l *SQLiteTaskLeaser, observedExpiry string, want bool) {
		t.Helper()
		owner, ok := any(l).(retirementOwner)
		if !ok {
			t.Fatal("storage has no durable effect retirement operation")
		}
		retired, err := owner.retireExpiredEffectGrant(ctx, ref, observedExpiry, "")
		if err != nil || retired != want {
			t.Fatalf("retirement = %t, %v, want %t", retired, err, want)
		}
	}
	retire(leaser, expiry, false)
	now = now.Add(time.Minute)
	retire(leaser, timefmt.Format(now.Add(-time.Second)), false)
	retire(leaser, expiry, true)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	restarted := newLeaser(reopened)
	retire(restarted, expiry, true)

	var saved string
	var current int64
	var attempt uint64
	var state, status string
	if err := reopened.DB().QueryRowContext(ctx, `SELECT external_effect_recovery_grant,
		lease_generation,run_attempt,external_effect_recovery_state,status FROM task_queue WHERE id=?`,
		grant.RowID).Scan(&saved, &current, &attempt, &state, &status); err != nil {
		t.Fatal(err)
	}
	var original struct {
		QueueID, TaskID, Source, RunID, Owner, Expiry string
		Generation                                    int64
		Attempt                                       uint64
		Host, WorkspaceKind                           string
	}
	if err := json.Unmarshal([]byte(saved), &original); err != nil {
		t.Fatal(err)
	}
	if original.QueueID != grant.RowID || original.TaskID != grant.TaskID || original.Source != root ||
		original.RunID != grant.Run.RunID || original.Owner != "original" || original.Expiry != expiry ||
		original.Generation != generation || original.Attempt != grant.Run.Attempt {
		t.Fatal("saved acquisition does not match the original grant")
	}
	var savedHost daemonproto.ProcessHostIdentity
	if err := json.Unmarshal([]byte(original.Host), &savedHost); err != nil || savedHost != host ||
		original.WorkspaceKind != daemonproto.ExternalEffectWorkspaceManaged {
		t.Fatal("saved acquisition did not retain the original host and workspace kind")
	}
	if current != generation+1 || attempt != grant.Run.Attempt || state != "evidence_required" || status != "leased" {
		t.Fatalf("retirement changed more than authority and custody: generation=%d attempt=%d state=%q status=%q", current, attempt, state, status)
	}
	_, err = restarted.RenewLease(ctx, ref)
	var loss *executor.LeaseLostError
	if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossRenewalRefused {
		t.Fatalf("retired generation did not lose authority by the generation fence: %v", err)
	}
	next, err := restarted.LeaseTask(ctx)
	assertEffectExpiryHeld(t, reopened, grant, next, err)
}

func TestEffectRetirementFromEmptyPollSurvivesReopen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "queue.db")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Now().UTC()
	newLeaser := func(s *SQLiteStore) *SQLiteTaskLeaser {
		l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
		if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := newLeaser(s)
	ctx := t.Context()
	if err := l.Enqueue(ctx, runQueueInput()); err != nil {
		t.Fatal(err)
	}
	original, err := l.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if _, err := s.DB().Exec(`CREATE TRIGGER stop_effect_classification BEFORE UPDATE OF external_effect_recovery_state ON task_queue
		WHEN NEW.external_effect_recovery_state='held' BEGIN SELECT RAISE(ABORT,'classification interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	next, err := l.LeaseTask(ctx)
	if next != nil || err == nil || !strings.Contains(err.Error(), "classification interrupted") ||
		externalEffectState(t, s, original.RowID) != "evidence_required" {
		t.Fatalf("poll did not stop between retirement and classification: %v", err)
	}
	checkRetired := func(s *SQLiteStore) string {
		t.Helper()
		var raw sql.NullString
		var fence int64
		if err := s.DB().QueryRow("SELECT external_effect_recovery_grant,lease_generation FROM task_queue WHERE id=?", original.RowID).Scan(&raw, &fence); err != nil {
			t.Fatal(err)
		}
		if !raw.Valid {
			t.Fatal("empty poll left no durable retirement")
		}
		var saved effectRetiredGrant
		if err := json.Unmarshal([]byte(raw.String), &saved); err != nil {
			t.Fatal(err)
		}
		if saved.QueueID != original.RowID || saved.RunID != original.Run.RunID ||
			strconv.FormatInt(saved.Generation, 10) != original.LeaseGeneration || fence != saved.Generation+1 {
			t.Fatal("custody or generation fence does not identify the original grant")
		}
		return raw.String
	}
	saved := checkRetired(s)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if _, err := reopened.DB().Exec("DROP TRIGGER stop_effect_classification"); err != nil {
		t.Fatal(err)
	}
	next, err = newLeaser(reopened).LeaseTask(ctx)
	if next != nil || !errors.Is(err, ErrQueueEmpty) || externalEffectState(t, reopened, original.RowID) != "held" {
		t.Fatalf("restarted poll did not classify the retired grant: %v", err)
	}
	if checkRetired(reopened) != saved {
		t.Fatal("restart replaced the original-grant tuple")
	}
}

func TestEffectRetirementSchedulerDefersUnclassifiedGrant(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
	if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if err := l.Enqueue(ctx, runQueueInput()); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Enter the scheduler recovery branch without supplying transfer material.
	// Unclassified grants must be deferred before transfer or release is used.
	if _, err := s.DB().Exec(`INSERT INTO dispatch_lifecycle_receipts
		(authority_kind,authority_id,authority_scope,operation_key,run_id,subject_id,effect_slot,
		effect_id,command_digest,effect_kind,applied_generation,binding,request_digest,receipt,acknowledged_at)
		VALUES('submission','owner','project','operation',?,?,'scheduler_transfer',
		'transfer','digest','scheduler_transfer',1,'{}','request','{}',?)`,
		grant.Run.RunID, grant.Run.RunID, timefmt.Format(now)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	err = s.WithTx(ctx, func(store storage.Store) error {
		tx := store.(*txStore)
		if err := reserveLeaseWriter(ctx, tx.tx); err != nil {
			return err
		}
		return tx.RecoverSchedulerPoolRun(ctx, grant.Run.RunID, func() time.Time { return now }, nil)
	})
	if err != nil {
		t.Fatalf("scheduler entered settlement without an effect decision: %v", err)
	}
}

func TestEffectRetirementUnpublishedPreparationMayRequeue(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
	if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	if err := l.Enqueue(ctx, runQueueInput()); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTaskPrepared(ctx, s, func(context.Context, storage.Store, *QueueLeaseRecord) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	expiry := timefmt.Format(now)
	if ok, err := l.retireExpiredEffectGrant(ctx, grant.Run.Lease, expiry, "runtime_origin_unverified"); err != nil || !ok {
		t.Fatalf("could not retire the prepared grant: %v", err)
	}
	if _, err := l.ResolvePreparedLease(ctx, grant); err != nil || externalEffectState(t, s, grant.RowID) != "evidence_required" {
		t.Fatalf("ordinary resolution changed custody: %v", err)
	}
	reason, err := l.ResolveUnpublishedPreparedLease(ctx, grant)
	if reason != executor.LeaseLossExpired || err != nil || externalEffectState(t, s, grant.RowID) != "pre_entry_verified" {
		t.Fatalf("unpublished grant did not verify pre-entry after retirement: %s, %v", reason, err)
	}
	next, err := l.LeaseTask(ctx)
	if err != nil || next == nil || next.Run.Attempt != grant.Run.Attempt+1 || next.RowID != grant.RowID {
		t.Fatalf("verified unpublished grant did not admit a successor: %v", err)
	}
}

func TestEffectRetirementColumnsThroughOpener(t *testing.T) {
	assertEffectRetirementColumns(t, newTestStore(t))
}

func assertEffectRetirementColumns(t *testing.T, s *SQLiteStore) {
	t.Helper()
	for _, column := range []string{"external_effect_recovery_grant", "external_effect_recovery_reason", "external_effect_recovery_workspace_kind", "external_effect_recovery_runtime_locator"} {
		var kind string
		var defaultValue sql.NullString
		if err := s.DB().QueryRow(`SELECT type,dflt_value FROM pragma_table_info('task_queue') WHERE name=?`, column).Scan(&kind, &defaultValue); err != nil {
			t.Errorf("production opener did not install %s: %v", column, err)
		} else if kind != "TEXT" || defaultValue.Valid {
			t.Errorf("column %s does not preserve absent historical evidence", column)
		}
	}
}

func TestEffectInvariantFailureDoesNotBlockUnrelatedAllocation(t *testing.T) {
	for _, tc := range []struct{ name, trigger, reason string }{
		{"retirement", "lease_generation", "retirement_changed"},
		{"classification", "external_effect_recovery_state", "classification_changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := t.Context()
			now := time.Date(2040, 1, 2, 0, 0, 0, 0, time.UTC)
			leaser := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
			if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			bad := runQueueInput()
			bad.TaskID = sessionTask(t, s).ID
			if err := leaser.Enqueue(ctx, bad); err != nil {
				t.Fatal(err)
			}
			original, err := leaser.LeaseTask(ctx)
			if err != nil {
				t.Fatal(err)
			}
			free := runQueueInput()
			if err := leaser.Enqueue(ctx, free); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().Exec(`CREATE TRIGGER ignore_effect_write BEFORE UPDATE OF ` + tc.trigger + ` ON task_queue
				WHEN OLD.status='leased' AND NEW.external_effect_recovery_reason='runtime_origin_unverified'
				BEGIN SELECT RAISE(IGNORE); END`); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			next, err := leaser.LeaseTask(ctx)
			if err != nil || next == nil || next.TaskID != free.TaskID {
				t.Fatalf("one invariant failure blocked unrelated allocation: %v", err)
			}
			var state, reason, generation string
			if err := s.DB().QueryRow(`SELECT external_effect_recovery_state,external_effect_recovery_reason,
				CAST(json_extract(external_effect_recovery_grant,'$.Generation') AS TEXT) FROM task_queue WHERE id=?`,
				original.RowID).Scan(&state, &reason, &generation); err != nil {
				t.Fatal(err)
			}
			if state != "held" || reason != tc.reason || generation != original.LeaseGeneration {
				t.Fatalf("invariant failure lost custody: state=%s reason=%s generation=%s", state, reason, generation)
			}
			var recorded bool
			if err := s.DB().QueryRow(`SELECT EXISTS(SELECT 1 FROM task_status_log
				WHERE task_id=? AND reason=?)`, bad.TaskID, "external-effect recovery: "+tc.reason).Scan(&recorded); err != nil || !recorded {
				t.Fatalf("invariant failure history missing bounded reason %q: %v", tc.reason, err)
			}
		})
	}
}

func TestUnreadableRetirementDoesNotBlockUnrelatedAllocation(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	now := time.Now().UTC()
	leaser := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"engine"})
	if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	enqueue := func() string {
		t.Helper()
		task := sessionTask(t, s).ID
		input := runQueueInput()
		input.TaskID = task
		if err := leaser.Enqueue(ctx, input); err != nil {
			t.Fatal(err)
		}
		return task
	}
	badTask := enqueue()
	bad, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	goodTask := enqueue()
	good, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	freeTask := enqueue()
	now = now.Add(2 * time.Minute)
	const unreadable = "{unreadable"
	if _, err := s.DB().Exec("UPDATE task_queue SET lease_generation=lease_generation+1, external_effect_recovery_grant=? WHERE id=?", unreadable, bad.RowID); err != nil {
		t.Fatal(err)
	}
	next, err := leaser.LeaseTask(ctx)
	if err != nil || next == nil || next.TaskID != freeTask {
		t.Fatalf("unreadable retirement prevented unrelated allocation: %v", err)
	}
	var retained string
	if err := s.DB().QueryRow("SELECT external_effect_recovery_grant FROM task_queue WHERE id=?", bad.RowID).Scan(&retained); err != nil || retained != unreadable {
		t.Fatalf("unreadable tuple was changed: %q %v", retained, err)
	}
	for _, tc := range []struct{ row, task, reason string }{
		{bad.RowID, badTask, "retirement_evidence_unreadable"},
		{good.RowID, goodTask, "runtime_origin_unverified"},
	} {
		var state, reason string
		err := s.DB().QueryRow("SELECT external_effect_recovery_state, external_effect_recovery_reason FROM task_queue WHERE id=?", tc.row).Scan(&state, &reason)
		if err != nil || state != "held" || reason != tc.reason {
			t.Fatalf("retirement disposition = %q/%q, want held/%q: %v", state, reason, tc.reason, err)
		}
		history, err := s.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: tc.task})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, transition := range history {
			found = found || transition.Reason == "external-effect recovery: "+tc.reason
		}
		if !found {
			t.Fatalf("hold did not record status history for %s", tc.reason)
		}
	}
}

func TestEffectRetirementAtGenerationLimitSurvivesReopen(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "queue.db")
	s, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	host := recoveryTestHost()
	probes := 0
	leaser := func(s *SQLiteStore) *SQLiteTaskLeaser {
		t.Helper()
		l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", root, []string{"engine"})
		if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
			t.Fatal(err)
		}
		l.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
		l.ConfigureExternalEffectRuntimeLocator(t.TempDir())
		l.effectRecoveryHost = func(context.Context) (daemonproto.ProcessHostIdentity, error) {
			probes++
			return host, nil
		}
		return l
	}
	ctx := t.Context()
	l := leaser(s)
	task := sessionTask(t, s).ID
	input := runQueueInput()
	input.TaskID, input.ProjectRoot = task, root
	if err := l.Enqueue(ctx, input); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec("UPDATE task_queue SET lease_generation=? WHERE task_id=?", int64(math.MaxInt64-1), task); err != nil {
		t.Fatal(err)
	}
	original, err := l.LeaseTask(WithProcessRecoverySelection(ctx, host))
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if next, err := l.LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("generation-limit poll returned replacement or unexpected error: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(path, root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	var status, state, reason, saved string
	var generation int64
	if err := reopened.DB().QueryRow(`SELECT status,external_effect_recovery_state,
		COALESCE(external_effect_recovery_reason,''),COALESCE(external_effect_recovery_grant,''),lease_generation
		FROM task_queue WHERE id=?`, original.RowID).Scan(&status, &state, &reason, &saved, &generation); err != nil {
		t.Fatal(err)
	}
	if status != "leased" || state != "held" || reason != "generation_exhausted" || generation != math.MaxInt64 {
		t.Fatalf("reopened exhausted row = %s/%s/%s at %d, want leased/held/generation_exhausted at the original generation", status, state, reason, generation)
	}
	var grant effectRetiredGrant
	if err := json.Unmarshal([]byte(saved), &grant); err != nil || grant.QueueID != original.RowID ||
		grant.TaskID != task || grant.Generation != generation || grant.RunID != original.Run.RunID ||
		grant.Expiry != timefmt.Format(now) {
		t.Fatalf("exhausted retirement lost original tuple: %v", err)
	}
	l = leaser(reopened)
	// A restart clock behind the old expiry must still refuse the exact grant.
	now = now.Add(-time.Second)
	var lost *executor.LeaseLostError
	if _, err := l.RenewLease(ctx, original.Run.Lease); !errors.As(err, &lost) {
		t.Fatalf("exhausted grant renewed behind its former expiry: %v", err)
	}
	now = now.Add(time.Second)
	before := probes
	if next, err := l.LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) || probes != before {
		t.Fatalf("held generation-limit row was retried: probes=%d, error=%v", probes-before, err)
	}
	history, err := reopened.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: task})
	if err != nil {
		t.Fatal(err)
	}
	recorded := 0
	for _, transition := range history {
		if transition.Reason == "external-effect recovery: generation_exhausted" {
			recorded++
		}
	}
	if recorded != 1 {
		t.Fatalf("exhausted hold committed %d history entries, want one", recorded)
	}
}

// TestEffectRetirementWholeMillisecondExpiry guards the normalized expiry read
// used by effect retirement. A stored expiry on a whole millisecond loses its
// trailing zeros when the DATETIME column is scanned directly, so a text
// comparison would place it after an instant inside its own millisecond and
// refuse an expired retirement. The normalized read keeps the fixed width and
// must retire at that instant.
func TestEffectRetirementWholeMillisecondExpiry(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(filepath.Join(root, "queue.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	// One lease TTL before a whole-millisecond expiry: the stored value ends in
	// ".842000000Z", which a bare DATETIME scan renders as ".842Z".
	expiry := time.Date(2026, 12, 21, 8, 19, 46, 842000000, time.UTC)
	now := expiry.Add(-time.Minute)
	leaser := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", root, []string{"engine"})
	leaser.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
	if err := leaser.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := leaser.Enqueue(ctx, QueueTaskRecord{
		AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), ProjectRoot: root,
		TaskID: "task", RawPayload: []byte(`{"task_spec":{"title":"work"},"required_engine":"engine"}`),
	}); err != nil {
		t.Fatal(err)
	}
	host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	grant, err := leaser.LeaseTask(WithProcessRecoverySelection(ctx, host))
	if err != nil {
		t.Fatal(err)
	}
	canonical := timefmt.Format(expiry)
	var driverRendered, normalized string
	if err := s.DB().QueryRow(`SELECT lease_expires_at, `+normalizedQueueExpiry("lease_expires_at")+` FROM task_queue WHERE id=?`, grant.RowID).Scan(&driverRendered, &normalized); err != nil {
		t.Fatal(err)
	}
	if driverRendered == canonical {
		t.Fatalf("fixture did not reproduce the driver's trimmed DATETIME rendering: %q", driverRendered)
	}
	if normalized != canonical {
		t.Fatalf("normalized expiry = %q, want fixed-width %q", normalized, canonical)
	}
	// The comparison instant is inside the same millisecond, after the expiry.
	now = expiry.Add(266 * time.Microsecond)
	retired, err := leaser.retireExpiredEffectGrant(ctx, executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}, canonical, "")
	if err != nil || !retired {
		t.Fatalf("retirement at instant %q for expiry %q = %t, %v; want true", timefmt.Format(now), canonical, retired, err)
	}
}
