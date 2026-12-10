package sqlite

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

const tmpdirHoldReason = "tmpdir_uncovered_changes"

type tmpdirLeaseFixture struct {
	s     *SQLiteStore
	l     *SQLiteTaskLeaser
	now   *time.Time
	root  string
	grant *QueueLeaseRecord
}

// leaseTmpdirFixture admits one pool run to a tmpdir worker whose registered
// private allocation root is root.
func leaseTmpdirFixture(t *testing.T, kind, root string) tmpdirLeaseFixture {
	t.Helper()
	ctx := t.Context()
	s := newTestStore(t)
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "crashed-worker", s.projectRoot, []string{"engine"})
	l.ConfigureExternalEffectWorkspaceKind(kind)
	l.ConfigureExternalEffectRuntimeLocator(root)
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
	return tmpdirLeaseFixture{s: s, l: l, now: &now, root: root, grant: grant}
}

func (f tmpdirLeaseFixture) successor(t *testing.T) *SQLiteTaskLeaser {
	t.Helper()
	other := NewSQLiteTaskLeaserWithProjectRoot(f.s.DB(), "successor-worker", f.s.projectRoot, []string{"engine"})
	other.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceTmpdir)
	other.ConfigureExternalEffectRuntimeLocator(f.root)
	if err := other.ConfigureLeaseClock(time.Minute, func() time.Time { return *f.now }); err != nil {
		t.Fatal(err)
	}
	return other
}

func (f tmpdirLeaseFixture) recordedLocator(t *testing.T) sql.NullString {
	t.Helper()
	var locator sql.NullString
	if err := f.s.DB().QueryRow(`SELECT external_effect_recovery_runtime_locator FROM task_queue WHERE id=?`, f.grant.Run.Lease.Token).Scan(&locator); err != nil {
		t.Fatal(err)
	}
	return locator
}

// tmpdirHeldShape is the held shape a discard of a retained tmpdir run relies
// on, with row-specific values reduced to whether they agree with the row.
type tmpdirHeldShape struct {
	Status, State, Reason, Kind string
	GenerationAdvanced          bool
	GrantFields                 string
	GrantNamesRow               bool
	GrantOwnerIsLeaseOwner      bool
	GrantGenerationIsOriginal   bool
	GrantKindTmpdir             bool
	GrantLocatorIsRecorded      bool
	GrantLocatorValid           bool
}

func readTmpdirHeldShape(t *testing.T, db *sql.DB, id string, originalGeneration int64) (tmpdirHeldShape, effectRetiredGrant) {
	t.Helper()
	var shape tmpdirHeldShape
	var owner, task, source, run string
	var reason, kind, locator, saved sql.NullString
	var generation int64
	if err := db.QueryRow(`SELECT status, COALESCE(leased_by,''), task_id, project_root, COALESCE(run_id,''),
		external_effect_recovery_state, external_effect_recovery_reason, external_effect_recovery_workspace_kind,
		external_effect_recovery_runtime_locator, external_effect_recovery_grant, lease_generation
		FROM task_queue WHERE id=?`, id).Scan(&shape.Status, &owner, &task, &source, &run, &shape.State, &reason, &kind,
		&locator, &saved, &generation); err != nil {
		t.Fatal(err)
	}
	shape.Reason, shape.Kind = reason.String, kind.String
	shape.GenerationAdvanced = generation == originalGeneration+1
	var grant effectRetiredGrant
	if saved.Valid {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(saved.String), &fields); err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(fields))
		for name := range fields {
			names = append(names, name)
		}
		slices.Sort(names)
		shape.GrantFields = strings.Join(names, ",")
		if err := json.Unmarshal([]byte(saved.String), &grant); err != nil {
			t.Fatal(err)
		}
	}
	shape.GrantNamesRow = grant.QueueID == id && grant.TaskID == task && grant.Source == source && grant.RunID == run
	shape.GrantOwnerIsLeaseOwner = owner != "" && grant.Owner == owner
	shape.GrantGenerationIsOriginal = grant.Generation == originalGeneration
	shape.GrantKindTmpdir = grant.WorkspaceKind != nil && *grant.WorkspaceKind == daemonproto.ExternalEffectWorkspaceTmpdir
	shape.GrantLocatorIsRecorded = grant.RuntimeLocator != nil && locator.Valid && *grant.RuntimeLocator == locator.String
	shape.GrantLocatorValid = grant.RuntimeLocator != nil && daemonproto.ValidWorkspaceRecoveryPath(*grant.RuntimeLocator)
	return shape, grant
}

func wantTmpdirHeldShape(fields string) tmpdirHeldShape {
	return tmpdirHeldShape{
		Status: queueStatusLeased, State: "held", Reason: tmpdirHoldReason, Kind: daemonproto.ExternalEffectWorkspaceTmpdir,
		GenerationAdvanced: true, GrantFields: fields, GrantNamesRow: true, GrantOwnerIsLeaseOwner: true,
		GrantGenerationIsOriginal: true, GrantKindTmpdir: true, GrantLocatorIsRecorded: true, GrantLocatorValid: true,
	}
}

func TestTmpdirAcquisitionRecordsTheAllocation(t *testing.T) {
	root := filepath.Join(t.TempDir(), "allocations")
	f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, root)
	want, err := executor.TmpdirAllocationPath(root, f.grant.Run.Lease)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.recordedLocator(t); !got.Valid || got.String != want {
		t.Fatalf("recorded allocation = %+v, want %q", got, want)
	}
}

func TestTmpdirAcquisitionRefusesAnUnusableAllocationRoot(t *testing.T) {
	for name, root := range map[string]string{"unregistered": "", "relative": "allocations", "unclean": "/tmp/../allocations"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			s := newTestStore(t)
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "worker", s.projectRoot, []string{"engine"})
			l.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceTmpdir)
			l.ConfigureExternalEffectRuntimeLocator(root)
			input := runQueueInput()
			input.ProjectRoot = s.projectRoot
			if err := l.Enqueue(ctx, input); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(ctx)
			if err == nil || grant != nil || errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("tmpdir grant without a usable allocation root: %+v, %v", grant, err)
			}
			var status string
			var generation int64
			if err := s.DB().QueryRow(`SELECT status, lease_generation FROM task_queue`).Scan(&status, &generation); err != nil {
				t.Fatal(err)
			}
			if status != queueStatusPending || generation != 0 {
				t.Fatalf("refused acquisition changed the row: status=%s generation=%d", status, generation)
			}
		})
	}
}

// TestExpiredTmpdirGrantIsHeldInTheLiveHoldShape pins the coordinator-side
// hold: a tmpdir grant whose worker died without a terminal report or a hold
// expires into exactly the held shape a live worker's hold writes, and no
// successor re-acquires it.
func TestExpiredTmpdirGrantIsHeldInTheLiveHoldShape(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "allocations")

	live := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, root)
	liveRef := live.grant.Run.Lease
	liveGeneration, _ := strconv.ParseInt(liveRef.Generation, 10, 64)
	bound := executor.WithLeaseBinding(ctx, executor.LeaseBinding{TaskID: live.grant.TaskID, ExecutionID: "execution", Lease: liveRef, Run: live.grant.Run})
	if err := live.l.HoldWorkspaceRecovery(bound, liveRef, tmpdirHoldReason, live.recordedLocator(t).String); err != nil {
		t.Fatal(err)
	}
	liveShape, _ := readTmpdirHeldShape(t, live.s.DB(), liveRef.Token, liveGeneration)

	crashed := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, root)
	ref := crashed.grant.Run.Lease
	generation, _ := strconv.ParseInt(ref.Generation, 10, 64)
	*crashed.now = crashed.now.Add(2 * time.Minute)
	successor := crashed.successor(t)
	var logs bytes.Buffer
	successor.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	if next, err := successor.LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("successor re-acquired the expired tmpdir grant: %+v, %v", next, err)
	}
	expiredShape, grant := readTmpdirHeldShape(t, crashed.s.DB(), ref.Token, generation)
	if want := wantTmpdirHeldShape(liveShape.GrantFields); liveShape != want || expiredShape != want {
		t.Fatalf("held shapes differ:\nlive    %+v\nexpired %+v\nwant    %+v", liveShape, expiredShape, want)
	}
	if grant.Owner != "crashed-worker" {
		t.Fatalf("expiry hold names %q, want the crashed grant's owner", grant.Owner)
	}
	holds, err := crashed.s.ListWorkspaceRecoveryHolds(ctx, crashed.s.projectRoot)
	if err != nil || len(holds) != 1 || holds[0].Reason != tmpdirHoldReason || holds[0].RuntimeLocator != *grant.RuntimeLocator || holds[0].LeaseGeneration != ref.Generation {
		t.Fatalf("expiry hold is not listed for the operator: %+v, %v", holds, err)
	}
	if !strings.Contains(logs.String(), "tmpdir_grant_expired_unreported") {
		t.Fatalf("expiry hold not logged: %s", logs.String())
	}
	assertNoLeaseToken(t, ref.Token, "expiry hold log", logs.String())
	assertNoLeaseToken(t, ref.Token, "recorded allocation", *grant.RuntimeLocator)
	assertNoLeaseToken(t, ref.Token, "recovery-list locator", holds[0].RuntimeLocator)
	processHolds, err := crashed.s.ListProcessHolds(ctx)
	if err != nil || len(processHolds) != 1 || processHolds[0].Lease != ref || processHolds[0].RetirementGeneration != strconv.FormatInt(generation+1, 10) {
		t.Fatalf("original process debt lost its fence: %+v, %v", processHolds, err)
	}
	// Polling again neither re-acquires nor rewrites the hold.
	if next, err := crashed.successor(t).LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("second poll re-acquired the held row: %+v, %v", next, err)
	}
	if again, _ := readTmpdirHeldShape(t, crashed.s.DB(), ref.Token, generation); again != expiredShape {
		t.Fatalf("second poll changed the hold: %+v", again)
	}
}

// Rows acquired before the allocation was recorded carry no locator. They are
// still held: blocking re-acquisition matters more than discardability.
func TestExpiredTmpdirGrantWithoutRecordedAllocationIsStillHeld(t *testing.T) {
	ctx := t.Context()
	f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, filepath.Join(t.TempDir(), "allocations"))
	ref := f.grant.Run.Lease
	if _, err := f.s.DB().Exec(`UPDATE task_queue SET external_effect_recovery_runtime_locator=NULL WHERE id=?`, ref.Token); err != nil {
		t.Fatal(err)
	}
	generation, _ := strconv.ParseInt(ref.Generation, 10, 64)
	*f.now = f.now.Add(2 * time.Minute)
	if next, err := f.successor(t).LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("successor re-acquired the pre-upgrade tmpdir grant: %+v, %v", next, err)
	}
	shape, grant := readTmpdirHeldShape(t, f.s.DB(), ref.Token, generation)
	want := wantTmpdirHeldShape(shape.GrantFields)
	want.GrantLocatorIsRecorded, want.GrantLocatorValid = false, false
	if shape != want || grant.RuntimeLocator != nil {
		t.Fatalf("pre-upgrade row not held: %+v grant=%+v", shape, grant)
	}
}

func TestExpiredGrantHoldControls(t *testing.T) {
	ctx := t.Context()
	t.Run("unexpired tmpdir grant", func(t *testing.T) {
		f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, filepath.Join(t.TempDir(), "allocations"))
		if next, err := f.successor(t).LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
			t.Fatalf("live grant re-acquired: %+v, %v", next, err)
		}
		var state string
		if err := f.s.DB().QueryRow(`SELECT external_effect_recovery_state FROM task_queue WHERE id=?`, f.grant.Run.Lease.Token).Scan(&state); err != nil || state != "out_of_scope" {
			t.Fatalf("live grant was held: %q, %v", state, err)
		}
	})
	t.Run("terminally reported tmpdir grant", func(t *testing.T) {
		f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, filepath.Join(t.TempDir(), "allocations"))
		if err := f.l.UpdateStatus(ctx, f.grant.Run.Lease.Token, queueStatusCompleted); err != nil {
			t.Fatal(err)
		}
		*f.now = f.now.Add(2 * time.Minute)
		_, _ = f.successor(t).LeaseTask(ctx)
		var status, state string
		if err := f.s.DB().QueryRow(`SELECT status, external_effect_recovery_state FROM task_queue WHERE id=?`, f.grant.Run.Lease.Token).Scan(&status, &state); err != nil || status != queueStatusCompleted || state == "held" {
			t.Fatalf("terminal row changed: status=%s state=%s err=%v", status, state, err)
		}
	})
	t.Run("scheduler-linked tmpdir grant", func(t *testing.T) {
		// Its expired grant belongs to the scheduler recovery owner, which
		// admission defers to; the expiry hold does not take it.
		f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, filepath.Join(t.TempDir(), "allocations"))
		if _, err := f.s.DB().Exec(`INSERT INTO dispatch_lifecycle_receipts
			(authority_kind,authority_id,authority_scope,operation_key,run_id,subject_id,effect_slot,
			effect_id,command_digest,effect_kind,applied_generation,binding,request_digest,receipt,acknowledged_at)
			VALUES('submission','owner','project','operation',?,?,'scheduler_transfer',
			'transfer','digest','scheduler_transfer',1,'{}','request','{}',?)`,
			f.grant.Run.RunID, f.grant.Run.RunID, timefmt.Format(*f.now)); err != nil {
			t.Fatal(err)
		}
		*f.now = f.now.Add(2 * time.Minute)
		_, _ = f.successor(t).LeaseTask(ctx)
		var state string
		if err := f.s.DB().QueryRow(`SELECT external_effect_recovery_state FROM task_queue WHERE id=?`, f.grant.Run.Lease.Token).Scan(&state); err != nil || state == "held" {
			t.Fatalf("scheduler-linked grant was held by the expiry path: %q, %v", state, err)
		}
	})
	t.Run("expired project-root grant", func(t *testing.T) {
		f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceProject, "")
		*f.now = f.now.Add(2 * time.Minute)
		other := NewSQLiteTaskLeaserWithProjectRoot(f.s.DB(), "successor-worker", f.s.projectRoot, []string{"engine"})
		other.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceProject)
		if err := other.ConfigureLeaseClock(time.Minute, func() time.Time { return *f.now }); err != nil {
			t.Fatal(err)
		}
		_, _ = other.LeaseTask(ctx)
		var state string
		if err := f.s.DB().QueryRow(`SELECT external_effect_recovery_state FROM task_queue WHERE id=?`, f.grant.Run.Lease.Token).Scan(&state); err != nil || state == "held" {
			t.Fatalf("project-root grant was held: %q, %v", state, err)
		}
	})
}

// A live worker that reports a different allocation than the one recorded at
// acquisition is held with the recorded one, and the mismatch is logged.
func TestLiveTmpdirHoldKeepsTheRecordedAllocation(t *testing.T) {
	ctx := t.Context()
	f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, filepath.Join(t.TempDir(), "allocations"))
	var logs bytes.Buffer
	f.l.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	ref := f.grant.Run.Lease
	generation, _ := strconv.ParseInt(ref.Generation, 10, 64)
	bound := executor.WithLeaseBinding(ctx, executor.LeaseBinding{TaskID: f.grant.TaskID, ExecutionID: "execution", Lease: ref, Run: f.grant.Run})
	reported := filepath.Join(os.TempDir(), "elsewhere")
	if err := f.l.HoldWorkspaceRecovery(bound, ref, tmpdirHoldReason, reported); err != nil {
		t.Fatal(err)
	}
	shape, grant := readTmpdirHeldShape(t, f.s.DB(), ref.Token, generation)
	if want := wantTmpdirHeldShape(shape.GrantFields); shape != want {
		t.Fatalf("mismatched report not held with the recorded allocation: %+v grant=%+v", shape, grant)
	}
	if !strings.Contains(logs.String(), "tmpdir_allocation_locator_mismatch") || !strings.Contains(logs.String(), reported) {
		t.Fatalf("mismatch not logged: %s", logs.String())
	}
	assertNoLeaseToken(t, ref.Token, "mismatch log", logs.String())
}

// assertNoLeaseToken pins that the lease token, private acquisition material,
// never reaches a published path or log line.
func assertNoLeaseToken(t *testing.T, token, surface, text string) {
	t.Helper()
	if token == "" || strings.Contains(text, token) {
		t.Fatalf("%s carries the lease token %q: %s", surface, token, text)
	}
}
