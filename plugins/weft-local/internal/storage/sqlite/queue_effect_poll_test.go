package sqlite

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSchedulerReconcileOrdinaryGrantDoesNotSampleBeforeWriter(t *testing.T) {
	root := t.TempDir()
	s, trace := NewRenewalTraceStoreForTest(t, root)
	ctx := t.Context()
	now := time.Now().UTC()
	leaser := effectPollLeaser(t, s, root, "worker", now)
	leaser.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceProject)
	effectPollEnqueue(t, leaser, root)
	grant, err := leaser.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	namespace, err := queueDedupNamespace(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	const reservation = "update dispatch_session_reservations set updated_at=updated_at where 0"
	trace.Reset(nil)
	clock := func() time.Time {
		if !slices.Contains(trace.Statements(), reservation) {
			t.Error("scheduler recovery sampled expiry before reserving the writer for an ordinary grant")
		}
		return now.Add(time.Minute)
	}
	params := daemonproto.SchedulerDispatchReconcileParams{
		Version: 1, ProviderNamespace: namespace, RepoRoot: root, RunID: grant.Run.RunID, Limit: 1,
	}
	if _, err := s.ReconcileSchedulerDispatch(ctx, params, clock, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(trace.Statements(), reservation) {
		t.Fatal("scheduler reconcile did not reach the ordinary writer")
	}
}

func TestAllocationEffectFastPathWithLiveGrants(t *testing.T) {
	var oneGrantStatements int
	for _, count := range []int{1, 128} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			root := t.TempDir()
			s, trace := NewRenewalTraceStoreForTest(t, root)
			now := time.Now().UTC()
			l := effectPollLeaser(t, s, root, "worker", now)
			for range count {
				effectPollEnqueue(t, l, root)
				if _, err := l.LeaseTask(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			effectPollEnqueue(t, l, root)
			trace.Reset(nil)
			if _, err := l.LeaseTask(t.Context()); err != nil {
				t.Fatal(err)
			}
			var reads int
			var probe string
			statements := trace.Statements()
			var writers int
			for _, q := range statements {
				if RenewalStatementKind(q) == "writer_reservation" {
					writers++
				}
			}
			if writers != 1 {
				t.Fatalf("live-only allocation reserved the writer %d times, want one allocation transaction", writers)
			}
			if count == 1 {
				oneGrantStatements = len(statements)
			} else if len(statements) != oneGrantStatements {
				t.Fatalf("allocation statements with %d live grants = %d, want %d as with one live grant", count, len(statements), oneGrantStatements)
			}
			for _, q := range statements {
				normalized := strings.ToLower(strings.Join(strings.Fields(q), " "))
				if strings.HasPrefix(normalized, "select ") && (strings.Contains(normalized, "external_effect_pre_entry_decisions") || strings.Contains(normalized, "q.external_effect_recovery_state='evidence_required'")) {
					reads++
					probe = q
				}
			}
			if reads != 1 {
				t.Fatalf("effect recovery reads = %d with %d live grants, want one indexed probe", reads, count)
			}
			rows, err := s.DB().QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+probe, timefmt.Format(now.Truncate(time.Second).Add(time.Second)), timefmt.Format(now), root, root, root)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			var expiryRange bool
			var plan []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan = append(plan, detail)
				expiryRange = expiryRange || strings.Contains(detail, "idx_task_queue_lease_expiry (status=? AND lease_expires_at")
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			if !expiryRange {
				t.Fatalf("due probe did not use the expiry range index: %v", plan)
			}
		})
	}
}

func TestRenewalMaintainsOnlyTheExistingExpiryIndex(t *testing.T) {
	store := newTestStore(t)
	rows, err := store.DB().QueryContext(t.Context(), `SELECT name FROM sqlite_schema WHERE type='index'
		AND tbl_name='task_queue' AND instr(lower(sql),'lease_expires_at')>0 ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var indexes []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		indexes = append(indexes, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if strings.Join(indexes, ",") != "idx_task_queue_lease_expiry" {
		t.Fatalf("renewal maintains expiry indexes %v, want only the original expiry index", indexes)
	}
}

func TestAllocationDoesNotMaintainARecoveryIndexOnTaskQueue(t *testing.T) {
	store := newTestStore(t)
	var count int
	if err := store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_schema WHERE type='index'
		AND tbl_name='task_queue' AND instr(lower(sql),'external_effect_recovery_state')>0`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("allocation maintains %d recovery indexes on the queue, want zero", count)
	}
}

func TestAllocationEffectDueIndexAcceptsLegacyExpiry(t *testing.T) {
	root := t.TempDir()
	s := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Second).Add(250 * time.Millisecond)
	old := effectPollLeaser(t, s, root, "old", now)
	expiries := []string{
		"now",
		now.Add(-time.Second).Format("2006-01-02 15:04:05"),
		strings.Replace(timefmt.Format(now.Truncate(time.Second)), ".000000000", "", 1),
		timefmt.Format(now),
		timefmt.Format(now.Add(time.Nanosecond)),
		now.Add(time.Second).Format("2006-01-02 15:04:05"),
	}
	grants := make([]string, 0, len(expiries))
	for range expiries {
		effectPollEnqueue(t, old, root)
		grant, err := old.LeaseTask(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		grants = append(grants, grant.RowID)
	}
	for i, expiry := range expiries {
		if _, err := s.DB().Exec("UPDATE task_queue SET lease_expires_at=? WHERE id=?", expiry, grants[i]); err != nil {
			t.Fatalf("store expiry %q: %v", expiry, err)
		}
	}
	poll := effectPollLeaser(t, s, root, "next", now)
	if _, err := poll.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) {
		t.Fatalf("legacy expiry poll: %v", err)
	}
	wantStates := []string{"evidence_required", "held", "held", "held", "evidence_required", "evidence_required"}
	for i, id := range grants {
		var state string
		if err := s.DB().QueryRow("SELECT external_effect_recovery_state FROM task_queue WHERE id=?", id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != wantStates[i] {
			t.Errorf("expiry %q: recovery state = %s, want %s", expiries[i], state, wantStates[i])
		}
	}
}

func TestConcurrentAllocationProbesExpiredGrantOnce(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	path := filepath.Join(root, "queue.db")
	const workers = 8
	stores := make([]*SQLiteStore, workers)
	for i := range stores {
		s, err := New(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		stores[i] = s
	}
	now := time.Now().UTC()
	old := effectPollLeaser(t, stores[0], root, "old", now)
	old.ConfigureExternalEffectRuntimeLocator(root)
	effectPollEnqueue(t, old, root)
	host := recoveryTestHost()
	ctx = WithProcessRecoverySelection(ctx, host)
	if _, err := old.LeaseTask(ctx); err != nil {
		t.Fatal(err)
	}
	for range workers {
		effectPollEnqueue(t, old, root)
	}
	entered := make(chan struct{}, workers)
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	var probes atomic.Int32
	pollers := make([]*SQLiteTaskLeaser, workers)
	for i, s := range stores {
		l := effectPollLeaser(t, s, root, fmt.Sprint(i), now.Add(time.Minute))
		l.effectRecoveryHost = func(ctx context.Context) (daemonproto.ProcessHostIdentity, error) {
			probes.Add(1)
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return daemonproto.ProcessHostIdentity{}, errors.New("fixture origin unavailable")
		}
		pollers[i] = l
	}
	done := make(chan error, workers)
	start := func(l *SQLiteTaskLeaser) { go func() { _, err := l.LeaseTask(ctx); done <- err }() }
	start(pollers[0])
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first poller did not probe")
	}
	for _, l := range pollers[1:] {
		start(l)
	}
	for range workers - 1 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-entered:
			t.Fatal("competing allocator probed the same due grant")
		case <-time.After(time.Second):
			t.Fatal("competing allocation stalled")
		}
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := probes.Load(); n != 1 {
		t.Fatalf("probes = %d; want 1", n)
	}
}

func TestAllocationSkipsBusyEffectRecord(t *testing.T) {
	source, err := executor.CanonicalWorktreePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitfixture.Init(t, source, gitfixture.InitOptions{Files: map[string]string{"file": "fixture"}})
	base, err := executor.CanonicalWorktreePath(filepath.Join(t.TempDir(), "managed"))
	if err != nil {
		t.Fatal(err)
	}
	s := newTestStore(t)
	now := time.Now().UTC()
	host := recoveryTestHost()
	ctx := WithProcessRecoverySelection(t.Context(), host)
	old := effectPollLeaser(t, s, source, "old", now)
	old.ConfigureExternalEffectRuntimeLocator(base)
	effectPollEnqueue(t, old, source)
	grant, err := old.LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: source, BaseDir: base,
		Lease: &executor.ManagedWorktreeLease{Ref: grant.Run.Lease, HeartbeatInterval: time.Second, ServerTime: now}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = p.Provision(ctx, executor.ProvisionOpts{RunID: grant.Run.RunID, TaskID: grant.TaskID, RepoURL: source, Lease: grant.Run.Lease}); err != nil {
		t.Fatal(err)
	}
	slot, reason := executor.LockManagedEffectRecovery(ctx, base, source, executor.ManagedEffectRecoveryKey{Lease: grant.Run.Lease, TaskID: grant.TaskID, RunID: grant.Run.RunID, Attempt: grant.Run.Attempt})
	if slot == nil {
		t.Fatalf("fixture record lock: %s", reason)
	}
	defer slot.Close()
	effectPollEnqueue(t, old, source)
	poller := effectPollLeaser(t, s, source, "next", now.Add(time.Minute))
	poller.effectRecoveryHost = func(context.Context) (daemonproto.ProcessHostIdentity, error) { return host, nil }
	next, err := poller.LeaseTask(ctx)
	if err != nil || next.RowID == grant.RowID {
		t.Fatalf("unrelated work not granted: %v", err)
	}
	var state, generation string
	if err := s.DB().QueryRow("SELECT external_effect_recovery_state,lease_generation FROM task_queue WHERE id=?", grant.RowID).Scan(&state, &generation); err != nil {
		t.Fatal(err)
	}
	if state != "evidence_required" || generation != grant.LeaseGeneration {
		t.Fatalf("allocation waited on busy record and changed its fence: %s/%s", state, generation)
	}
	expiredOwner := effectPollLeaser(t, s, source, "old", now.Add(time.Minute))
	bound := executor.WithLeaseBinding(ctx, executor.LeaseBinding{TaskID: grant.TaskID, Run: grant.Run, Lease: grant.Run.Lease})
	err = expiredOwner.WithLeaseMutation(bound, s, false, func(context.Context, storage.Store) error {
		t.Error("expired grant reached the mutation callback while its record was busy")
		return nil
	})
	var loss *executor.LeaseLostError
	if !errors.As(err, &loss) || loss.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("busy record let the expired grant retain writer authority: %v", err)
	}
}

func effectPollLeaser(t *testing.T, s *SQLiteStore, root, worker string, now time.Time) *SQLiteTaskLeaser {
	t.Helper()
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), worker, root, []string{"engine"})
	l.ConfigureExternalEffectWorkspaceKind(daemonproto.ExternalEffectWorkspaceManaged)
	if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
		t.Fatal(err)
	}
	return l
}

func effectPollEnqueue(t *testing.T, l *SQLiteTaskLeaser, root string) {
	t.Helper()
	in := runQueueInput()
	in.ProjectRoot = root
	if err := l.Enqueue(t.Context(), in); err != nil {
		t.Fatal(err)
	}
}
