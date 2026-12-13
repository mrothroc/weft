package adhoclease_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/sqliteguard/sqliteguardtest"
	"wefthq.dev/weft/internal/testutil/adhoclegacy"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type fixture struct {
	store   *adhoclease.Store
	config  adhoclease.Config
	request adhoclease.GrantRequest
	db      *sql.DB
	clock   atomic.Int64
	onNow   atomic.Pointer[func()]
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := newUnopenedFixture(t)
	var err error
	f.store, err = adhoclease.Open(t.Context(), f.config)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func newUnopenedFixture(t *testing.T, legacy ...bool) *fixture {
	t.Helper()
	f := &fixture{}
	f.clock.Store(time.Now().UTC().UnixNano())
	root := t.TempDir()
	path := filepath.Join(root, "daemon.db")
	if len(legacy) > 0 && legacy[0] {
		adhoclegacy.CreateJournal(t, path)
	}
	// A loaded runner can spend the production 5s bound on the fixture's cold
	// WAL switch or COMMIT; the test already granted a budget, so use it.
	sqliteguardtest.SetStoreBudgetFromDeadline(t)
	journal := admissionstore.New(path)
	record, _, err := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "key", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "fixture-run" })
	if err != nil {
		t.Fatal(err)
	}
	admission, err := journal.Stamp(t.Context(), record, time.Unix(0, f.clock.Load()).UTC())
	if err != nil {
		t.Fatal(err)
	}
	runtimeRoot := filepath.Join(root, "runtime")
	if err = os.Mkdir(runtimeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtimeRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	f.config = adhoclease.Config{Path: path, Layout: layout, IssuerDirectory: filepath.Join(t.TempDir(), "issuer")}
	f.config.Now = func() time.Time {
		if hook := f.onNow.Load(); hook != nil {
			(*hook)()
		}
		return time.Unix(0, f.clock.Load()).UTC()
	}
	f.db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var closeErr error
		if f.store != nil {
			closeErr = f.store.Close()
		}
		if err := errors.Join(closeErr, f.db.Close()); err != nil {
			t.Error(err)
		}
	})
	sourceRoot := filepath.Join(root, "source")
	if err := os.Mkdir(sourceRoot, 0700); err != nil {
		t.Fatal(err)
	}
	source, err := filepath.EvalSymlinks(sourceRoot)
	if err != nil {
		t.Fatal(err)
	}
	f.request = adhoclease.GrantRequest{Admission: admission, SourceRoot: source, TTL: time.Second, Cadence: 20 * time.Millisecond}
	return f
}
func (f *fixture) grant(t *testing.T) adhoclease.Grant {
	t.Helper()
	g, err := f.store.Acquire(t.Context(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	return g
}
func operation(t *testing.T, kind string) adhoclease.Operation {
	t.Helper()
	op, err := adhoclease.NewOperation(kind, map[string]string{"value": "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	return op
}
func TestGrantAttemptAndGeneration(t *testing.T) {
	f := newFixture(t)
	invalid := f.request
	invalid.TTL = 0
	if _, err := f.store.Acquire(t.Context(), invalid); err == nil {
		t.Fatal("invalid grant admitted")
	}
	var epochs int
	if err := f.db.QueryRow("SELECT count(*) FROM adhoc_run_epochs").Scan(&epochs); err != nil {
		t.Fatal(err)
	}
	if epochs != 0 {
		t.Fatal("pre-grant refusal consumed attempt")
	}
	g := f.grant(t)
	if g.Run.Attempt != 1 || g.Run.Lease.Generation != "1" {
		t.Fatalf("first grant identity: attempt=%d generation=%s", g.Run.Attempt, g.Run.Lease.Generation)
	}
	for range 3 {
		ack, err := f.store.Renew(t.Context(), g)
		if err != nil {
			t.Fatal(err)
		}
		if ack.Lease != g.Run.Lease {
			t.Fatal("renewal changed acquisition")
		}
	}
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal("repeat fence:", err)
	}
	next := f.grant(t)
	if next.Run.Attempt != 2 || next.Run.Lease.Generation != "3" || next.OwnerID == g.OwnerID || next.Run.Lease.Token == g.Run.Lease.Token {
		t.Fatal("regrant failed to advance independent attempt/fence/writer")
	}
	if _, err := f.store.Renew(t.Context(), g); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("stale renewal accepted:", err)
	}
	stale := next
	stale.Run.Lease.Generation = g.Run.Lease.Generation
	if err := f.store.RecordIntent(t.Context(), stale, operation(t, "progress"), adhoclease.Active); err == nil {
		t.Fatal("stale-generation write admitted")
	}
}
func TestConcurrentGrantRenewExpiry(t *testing.T) {
	f := newFixture(t)
	var acquired atomic.Int32
	var winner adhoclease.Grant
	var mu sync.Mutex
	var group sync.WaitGroup
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			g, err := f.store.Acquire(t.Context(), f.request)
			if err == nil {
				acquired.Add(1)
				mu.Lock()
				winner = g
				mu.Unlock()
			} else if !errors.Is(err, adhoclease.ErrConflict) {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	if acquired.Load() != 1 || winner.Run.Attempt != 1 {
		t.Fatalf("grant winners=%d attempt=%d", acquired.Load(), winner.Run.Attempt)
	}
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			for range 4 {
				if _, err := f.store.Renew(t.Context(), winner); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	group.Wait()
	var attempt int
	if err := f.db.QueryRow("SELECT attempt_counter FROM adhoc_run_epochs").Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	if attempt != 1 {
		t.Fatal("renewals consumed attempts")
	}
	f.clock.Add(int64(2 * time.Second))
	for range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, err := f.store.Renew(t.Context(), winner); !errors.Is(err, executor.ErrLeaseLost) {
				t.Error("concurrent expired renewal admitted", err)
			}
		}()
	}
	group.Wait()
	op := operation(t, "progress")
	if err := f.store.RecordIntent(t.Context(), winner, op, adhoclease.Active); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("expired effect admitted:", err)
	}
	if _, err := f.store.Renew(t.Context(), winner); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatal("expired grant revived:", err)
	}
}
func TestExpiryAndStaleWriterFenceEffects(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	op := operation(t, "progress")
	if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(int64(2 * time.Second))
	effects := 0
	err := f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, func() error { effects++; return nil })
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossExpired || effects != 0 {
		t.Fatal("expiry did not fence actual callback:", err, effects)
	}
	forged := g
	forged.OwnerID = "other-writer"
	if err = f.store.RecordIntent(t.Context(), forged, operation(t, "progress"), adhoclease.Active); err == nil {
		t.Fatal("foreign writer admitted")
	}
}
func TestOperationReceiptsAndOneTerminal(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	op := operation(t, "progress")
	if err := f.store.ApplyLocal(t.Context(), g, op); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.ReadReceipt(t.Context(), g, op)
	if err != nil || receipt != f.store.Receipt(g, op) {
		t.Fatal("receipt mismatch:", err)
	}
	changed := op
	changed.Digest = "changed"
	if err = f.store.RecordIntent(t.Context(), g, changed, adhoclease.Active); err == nil {
		t.Fatal("changed intent accepted")
	}
	if err = f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, func() error { t.Error("confirmed operation replayed"); return nil }); err == nil {
		t.Fatal("physical replay admitted")
	}
	if err = f.store.SubmitTerminal(t.Context(), g, operation(t, "complete")); err != nil {
		t.Fatal(err)
	}
	if err = f.store.SubmitTerminal(t.Context(), g, operation(t, "fail")); err == nil {
		t.Fatal("second terminal report accepted")
	}
	if err = f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.ReadReceipt(t.Context(), g, op); err != nil {
		t.Fatal("retired receipt cannot be inspected:", err)
	}
}
func TestReporterUsesHostReceipts(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	reporter := f.store.NewReporter(g, func(from, to string) bool { return from == "" && to == "work" })
	ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
	if err := reporter.Progress(context.Background(), g.Run.Lease.Token, 5, "fixture"); err == nil {
		t.Fatal("unbound report accepted")
	}
	if err := reporter.Progress(ctx, g.Run.Lease.Token, 5, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := reporter.EnterWorkflowState(ctx, g.Run.Lease.Token, "", "work"); err != nil {
		t.Fatal(err)
	}
	if err := reporter.EnterWorkflowState(ctx, g.Run.Lease.Token, "work", "unknown"); err == nil {
		t.Fatal("unadmitted edge accepted")
	}
	var count int
	if err := f.db.QueryRow("SELECT count(*) FROM adhoc_operations WHERE state='confirmed'").Scan(&count); err != nil || count != 2 {
		t.Fatal("reports not physically committed:", count, err)
	}
}
func TestRenewalBusyDeadline(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	conn, err := f.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err = conn.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = f.store.Renew(ctx, g)
	var attempt *executor.RenewalTransientError
	if !errors.As(err, &attempt) || !executor.IsRenewalTransient(err, g.Binding()) || attempt.Category != "store_busy" || attempt.Phase != "renewal_update" {
		t.Fatal("busy mapping is not a bound transient:", err)
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatal("renewal waited beyond rolling RPC budget")
	}
}
func TestPinnedLocatorAndLockReplacementRefuse(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	cfg := f.config
	different := filepath.Join(t.TempDir(), "runtime")
	if err := os.Mkdir(different, 0700); err != nil {
		t.Fatal(err)
	}
	var err error
	cfg.Layout, err = runtimepath.Resolve(different, "")
	if err != nil {
		t.Fatal(err)
	}
	if other, err := adhoclease.Open(t.Context(), cfg); err == nil {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
		t.Fatal("foreign locator adopted")
	}
	files, err := filepath.Glob(filepath.Join(f.config.Layout.AdhocEffectLocks(), "*.lock"))
	if err != nil || len(files) != 1 {
		t.Fatal("lock allocation:", err)
	}
	if err = os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(files[0], nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err = f.store.RecordIntent(t.Context(), g, operation(t, "progress"), adhoclease.Active); err == nil {
		t.Fatal("replacement lock inode adopted")
	}
}

func TestPhaseAdmissionAndReadAuthorization(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "opaque-reference"
	g := f.grant(t)
	if _, err := f.store.Renew(t.Context(), g); err == nil {
		t.Fatal("acquiring grant renewed before activation")
	}
	if err := f.store.RecordIntent(t.Context(), g, operation(t, "progress"), adhoclease.Acquiring); err == nil {
		t.Fatal("acquiring grant admitted ordinary work")
	}
	reserve := operation(t, "reserve")
	if err := f.store.RecordIntent(t.Context(), g, reserve, adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	binding, err := f.store.RequestTaskBinding(t.Context(), g, "fixture-owner", "fixture-store", "fixture-actor")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithGrantEffect(t.Context(), g, reserve, adhoclease.Acquiring, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Confirm(t.Context(), g, reserve, f.store.Receipt(g, reserve)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, []byte(`{"fixture_policy_receipt":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ActivateTaskBinding(t.Context(), g, binding); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ApplyLocal(t.Context(), g, operation(t, "progress")); err != nil {
		t.Fatal(err)
	}
	op := operation(t, "complete")
	if err := f.store.SubmitTerminal(t.Context(), g, op); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordIntent(t.Context(), g, operation(t, "progress"), adhoclease.Settling); err == nil {
		t.Fatal("settling grant admitted new ordinary report")
	}
	forged := g
	forged.OwnerID = "foreign"
	if _, err := f.store.ReadReceipt(t.Context(), forged, op); err == nil {
		t.Fatal("foreign writer inspected receipt")
	}
}

func TestUnacknowledgedEffectCannotExecuteAgain(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	op := operation(t, "progress")
	if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	effects := 0
	effect := func() error { effects++; return nil }
	if err := f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, effect); err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, effect); err == nil {
		t.Fatal("unacknowledged operation executed twice")
	}
	if effects != 1 {
		t.Fatalf("physical effects=%d want one", effects)
	}
	if err := f.store.Confirm(t.Context(), g, op, f.store.Receipt(g, op)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ReadReceipt(t.Context(), g, op); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryRequiresOperationAndProcessDrain(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	unknown := operation(t, "progress")
	if err := f.store.RecordIntent(t.Context(), g, unknown, adhoclease.Active); err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithGrantEffect(t.Context(), g, unknown, adhoclease.Active, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	release := operation(t, "release")
	if err := f.store.RecordIntent(t.Context(), g, release, adhoclease.Recovery); err == nil {
		t.Fatal("recovery admitted with uncertain effect")
	}
	if err := f.store.Confirm(t.Context(), g, unknown, f.store.Receipt(g, unknown)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`INSERT INTO adhoc_execution_drains(execution_id,lease_token,runner_pid,runner_start_identity,phase,updated_at) VALUES('fixture-execution',?,1,'fixture-birth','unknown','fixture-time')`, g.Run.Lease.Token); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordIntent(t.Context(), g, release, adhoclease.Recovery); err == nil {
		t.Fatal("recovery admitted with unknown process drain")
	}
	if _, err := f.db.Exec("UPDATE adhoc_execution_drains SET phase='drained' WHERE execution_id='fixture-execution'"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordIntent(t.Context(), g, release, adhoclease.Recovery); err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithGrantEffect(t.Context(), g, release, adhoclease.Recovery, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}
