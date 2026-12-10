package sqlite

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func linkToScheduler(t *testing.T, f tmpdirLeaseFixture) {
	t.Helper()
	if _, err := f.s.DB().Exec(`INSERT INTO dispatch_lifecycle_receipts
		(authority_kind,authority_id,authority_scope,operation_key,run_id,subject_id,effect_slot,
		effect_id,command_digest,effect_kind,applied_generation,binding,request_digest,receipt,acknowledged_at)
		VALUES('submission','owner','project','operation',?,?,'scheduler_transfer',
		'transfer','digest','scheduler_transfer',1,'{}','request','{}',?)`,
		f.grant.Run.RunID, f.grant.Run.RunID, timefmt.Format(*f.now)); err != nil {
		t.Fatal(err)
	}
}

func recoverSchedulerRun(t *testing.T, f tmpdirLeaseFixture) error {
	t.Helper()
	ctx := t.Context()
	return f.s.WithTx(ctx, func(store storage.Store) error {
		tx := store.(*txStore)
		if err := reserveLeaseWriter(ctx, tx.tx); err != nil {
			return err
		}
		return tx.RecoverSchedulerPoolRun(ctx, f.grant.Run.RunID, func() time.Time { return *f.now }, nil)
	})
}

// TestSchedulerRecoveryHoldsAnExpiredTmpdirGrant pins the scheduler recovery
// owner's tmpdir arm at storage level. An expired scheduler-linked tmpdir
// grant is held in the shared held shape under its recorded allocation and is
// not returned to pending; a project-root grant goes on to today's re-dispatch
// path, which without a release is the lifecycle-required refusal before any
// queue write. (pluginserver TestSchedulerRecoveryHoldsExpiredTmpdirRun drives
// the same pair through a real transfer to pending.)
func TestSchedulerRecoveryHoldsAnExpiredTmpdirGrant(t *testing.T) {
	root := filepath.Join(t.TempDir(), "allocations")
	f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, root)
	linkToScheduler(t, f)
	ref := f.grant.Run.Lease
	generation, _ := strconv.ParseInt(ref.Generation, 10, 64)
	*f.now = f.now.Add(2 * time.Minute)
	if err := recoverSchedulerRun(t, f); err != nil {
		t.Fatalf("scheduler recovery refused the expired tmpdir grant: %v", err)
	}
	shape, grant := readTmpdirHeldShape(t, f.s.DB(), ref.Token, generation)
	if want := wantTmpdirHeldShape(shape.GrantFields); shape != want || grant.Owner != "crashed-worker" {
		t.Fatalf("scheduler recovery of an expired tmpdir grant:\ngot  %+v owner=%q\nwant %+v", shape, grant.Owner, want)
	}

	project := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceProject, "")
	linkToScheduler(t, project)
	*project.now = project.now.Add(2 * time.Minute)
	err := recoverSchedulerRun(t, project)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Details[daemonproto.ErrorKindDetailKey] != daemonproto.ErrorKindLifecycleRequired {
		t.Fatalf("project-root grant left the re-dispatch path: %v", err)
	}
	var status, state string
	if err := project.s.DB().QueryRow(`SELECT status, external_effect_recovery_state FROM task_queue WHERE id=?`, project.grant.Run.Lease.Token).Scan(&status, &state); err != nil || status != queueStatusLeased || state == "held" {
		t.Fatalf("project-root grant changed before re-dispatch: %s/%s %v", status, state, err)
	}
}

// TestAdmissionHoldsAnExpiredTmpdirGrantWithoutTheReapStep pins admission's
// own in-transaction hold: a grant that expires after this poll's committed
// reap pre-step reaches grantAdmission directly. Selection never admits an
// expired leased row, so an empty poll leaves it untouched for the next
// committed hold (control); a poll that admits other work must commit the hold
// with that admission, which only the in-transaction hold does.
func TestAdmissionHoldsAnExpiredTmpdirGrantWithoutTheReapStep(t *testing.T) {
	for _, other := range []bool{false, true} {
		t.Run("other work queued="+strconv.FormatBool(other), func(t *testing.T) {
			ctx := t.Context()
			f := leaseTmpdirFixture(t, daemonproto.ExternalEffectWorkspaceTmpdir, filepath.Join(t.TempDir(), "allocations"))
			ref := f.grant.Run.Lease
			generation, _ := strconv.ParseInt(ref.Generation, 10, 64)
			if other {
				input := runQueueInput()
				task := enterCheckedSQLiteWork(t, f.s, sessionTask(t, f.s))
				input.TaskID, input.ProjectRoot = task.ID, f.s.projectRoot
				if err := f.l.Enqueue(ctx, input); err != nil {
					t.Fatal(err)
				}
			}
			*f.now = f.now.Add(2 * time.Minute)
			successor := f.successor(t)
			rootFilter, rootArgs := leaseRootAdmission(successor.queueRoot)
			if rootFilter != "" {
				rootFilter = "AND " + rootFilter
			}
			var admitted *QueueLeaseRecord
			err := successor.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
				if err := reserveLeaseWriter(ctx, tx); err != nil {
					return err
				}
				now := successor.now().UTC()
				var err error
				admitted, err = successor.grantAdmission(ctx, tx, now, now.Add(time.Minute), rootFilter, rootArgs, 1)
				return err
			})
			shape, _ := readTmpdirHeldShape(t, f.s.DB(), ref.Token, generation)
			if !other {
				if admitted != nil || !errors.Is(err, ErrQueueEmpty) {
					t.Fatalf("admission re-admitted the expired tmpdir grant: %+v, %v", admitted, err)
				}
				var owner string
				var current int64
				if err := f.s.DB().QueryRow(`SELECT COALESCE(leased_by,''), lease_generation FROM task_queue WHERE id=?`, ref.Token).Scan(&owner, &current); err != nil || owner != "crashed-worker" || current != generation {
					t.Fatalf("empty poll changed the expired grant: %s/%d %v", owner, current, err)
				}
				return
			}
			if err != nil || admitted == nil || admitted.RowID == ref.Token {
				t.Fatalf("admission did not admit the other work: %+v, %v", admitted, err)
			}
			if shape != wantTmpdirHeldShape(shape.GrantFields) {
				t.Fatalf("admission did not commit the hold with its admission: %+v", shape)
			}
		})
	}
}
