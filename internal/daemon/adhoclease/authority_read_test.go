package adhoclease_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

type authorityReadConnector struct {
	path          string
	cause         error
	remaining     atomic.Int32
	reads, writes atomic.Int32
	fire          func()
}

func (c *authorityReadConnector) Driver() driver.Driver { return &sqlite.Driver{} }
func (c *authorityReadConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.Driver().Open(c.path)
	if err != nil {
		return nil, err
	}
	return &authorityReadConn{Conn: conn, owner: c}, nil
}

type authorityReadConn struct {
	driver.Conn
	owner *authorityReadConnector
}

func (c *authorityReadConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.HasPrefix(query, "SELECT state,expires_at,generation=") {
		c.owner.reads.Add(1)
		if c.owner.remaining.Add(-1) >= 0 {
			if c.owner.fire != nil {
				c.owner.fire()
			}
			return nil, c.owner.cause
		}
	}
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}
func (c *authorityReadConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.owner.writes.Add(1)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

func injectAuthorityRead(t *testing.T, f *fixture, cause error, count int32) *authorityReadConnector {
	t.Helper()
	probe := &authorityReadConnector{path: f.config.Path + "?_pragma=busy_timeout(5000)", cause: cause}
	probe.remaining.Store(count)
	db := sql.OpenDB(probe)
	restore := adhoclease.SwapWriterForTest(f.store, db)
	t.Cleanup(func() {
		restore()
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return probe
}

func assertAuthorityTransient(t *testing.T, err error, g adhoclease.Grant, cause error, category string) {
	t.Helper()
	var transient *executor.RenewalTransientError
	if errors.Is(err, executor.ErrLeaseLost) || !errors.As(err, &transient) || !executor.IsRenewalTransient(err, g.Binding()) || transient.Category != category || transient.Phase != "authority_read" || !errors.Is(err, cause) {
		t.Fatalf("authority read failure became definite loss or lost bound transient facts: %v", err)
	}
}

// The four original overlay cases are permanent and attributed to the caller
// context at the selected query, rather than an invented internal deadline.
func TestContinuityTransientMustNotPoisonRenewal(t *testing.T) {
	for _, failure := range []string{"deadline", "canceled", "busy", "locked"} {
		t.Run(failure, func(t *testing.T) {
			for _, selected := range continuityQueries {
				t.Run(selected.name, func(t *testing.T) {
					f := newFixture(t)
					g := f.grant(t)
					if _, err := f.store.Renew(t.Context(), g); err != nil {
						t.Fatal(err)
					}
					before := continuityExpiry(t, f, g)
					ctx, fire := continuityFailureContext(t, failure)
					var cause error
					calls, restore := injectContinuityQuery(t, f, selected.query, func(context.Context) error { cause = fire(); return fmt.Errorf("selected read: %w", cause) })
					effects, denied := recordContinuityProbe(ctx, f, g)
					restore()
					if calls.Load() != 1 || denied == nil || effects != 0 {
						t.Fatalf("query/effect positive control: calls=%d err=%v effects=%d", calls.Load(), denied, effects)
					}
					if !errors.Is(denied, cause) {
						t.Errorf("continuity wrapper discarded transient cause: %v", denied)
					}
					assertContinuityState(t, f, "unresolved")
					assertNoContinuityExtension(t, f, g, before)
					f.clock.Add(int64(100 * time.Millisecond))
					if _, err := f.store.Renew(t.Context(), g); err != nil {
						t.Errorf("transient check poisoned healthy renewal: check=%v renewal=%v", denied, err)
					}
					assertContinuityState(t, f, "validated")
				})
			}
		})
	}
}

func TestContinuityUnresolvedLifecycle(t *testing.T) {
	for _, outcome := range []string{"success", "transient_again", "hard"} {
		t.Run(outcome, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			adhoclease.SetContinuityUnresolvedForTest(f.store)
			before := continuityExpiry(t, f, g)
			f.clock.Add(int64(100 * time.Millisecond))
			var calls *atomic.Int32
			if outcome != "success" {
				cause := error(renewalCodeError(5))
				if outcome == "hard" {
					cause = errors.New("unknown continuity read failure")
				}
				calls, _ = injectContinuityQuery(t, f, continuityFormatQuery, func(context.Context) error { return cause })
			}
			_, err := f.store.Renew(t.Context(), g)
			switch outcome {
			case "success":
				if err != nil {
					t.Errorf("healthy revalidation failed: %v", err)
				}
				assertContinuityState(t, f, "validated")
				if continuityExpiry(t, f, g) == before {
					t.Error("positive control: successful renewal did not extend expiry")
				}
			case "transient_again":
				if !executor.IsRenewalTransient(err, g.Binding()) {
					t.Errorf("unresolved revalidation must return a bound transient: %v", err)
				}
				assertContinuityState(t, f, "unresolved")
				assertNoContinuityExtension(t, f, g, before)
			case "hard":
				assertContinuityHardRenewal(t, err)
				assertContinuityState(t, f, "quarantined")
				assertNoContinuityExtension(t, f, g, before)
			}
			if calls != nil && calls.Load() != 1 {
				t.Errorf("renewal skipped revalidation: reads=%d", calls.Load())
			}
		})
	}
}

func TestContinuityUnresolvedRenewalValidatesBeforeUpdate(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	adhoclease.SetContinuityUnresolvedForTest(f.store)
	var validated, updates atomic.Int32
	db := continuityProbeDB(t, f, func(_ context.Context, query string) (driver.Rows, error, bool) {
		if query == continuityHeadQuery {
			validated.Add(1)
		}
		return nil, nil, false
	})
	restore := adhoclease.SwapCheckpointWriterForTest(f.store, db)
	defer restore()
	installContinuityRenewalProbe(t, f, func(context.Context, string) {
		updates.Add(1)
		if validated.Load() == 0 {
			t.Error("expiry UPDATE admitted before continuity head validation")
		}
	})
	f.clock.Add(int64(100 * time.Millisecond))
	if _, err := f.store.Renew(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if validated.Load() < 1 || updates.Load() != 1 {
		t.Errorf("want validation then one UPDATE, reads=%d updates=%d", validated.Load(), updates.Load())
	}
}

func TestContinuityDivergenceBehindTransientBlocksRenewal(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	retainContinuityDivergence(t, f, g)
	before := continuityExpiry(t, f, g)
	_, restore := injectContinuityQuery(t, f, continuityFormatQuery, func(context.Context) error { return renewalCodeError(5) })
	effects, err := recordContinuityProbe(t.Context(), f, g)
	restore() // Restore only the reader, never the divergent database head.
	if err == nil || effects != 0 {
		t.Fatalf("transient did not deny recording: err=%v effects=%d", err, effects)
	}
	assertContinuityState(t, f, "unresolved")
	f.clock.Add(int64(100 * time.Millisecond))
	_, err = f.store.Renew(t.Context(), g)
	assertContinuityHardRenewal(t, err)
	assertContinuityState(t, f, "quarantined")
	assertNoContinuityExtension(t, f, g, before)
}

func TestContinuityHardFailuresQuarantine(t *testing.T) {
	for _, failure := range []string{"divergence", "missing", "unknown"} {
		t.Run(failure, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			switch failure {
			case "divergence":
				retainContinuityDivergence(t, f, g)
			case "missing":
				if _, err := f.db.Exec("DELETE FROM adhoc_continuity WHERE id=1"); err != nil {
					t.Fatal(err)
				}
			case "unknown":
				_, restore := injectContinuityQuery(t, f, continuityFormatQuery, func(context.Context) error { return errors.New("unknown reader error") })
				defer restore()
			}
			before := continuityExpiry(t, f, g)
			effects, err := recordContinuityProbe(t.Context(), f, g)
			if err == nil || effects != 0 {
				t.Fatalf("hard check admitted callback: err=%v effects=%d", err, effects)
			}
			assertContinuityState(t, f, "quarantined")
			_, err = f.store.Renew(t.Context(), g)
			assertContinuityHardRenewal(t, err)
			assertNoContinuityExtension(t, f, g, before)
		})
	}
}

func TestVerifyCommittedIssuerPreservesReadFailures(t *testing.T) {
	queries := append([]struct{ name, query string }{{"identity", "SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'"}}, continuityQueries...)
	for _, selected := range queries {
		t.Run(selected.name, func(t *testing.T) {
			f := newFixture(t)
			cause := fmt.Errorf("wrapped driver cause: %w", renewalCodeError(5))
			var calls atomic.Int32
			db := continuityProbeDB(t, f, func(_ context.Context, query string) (driver.Rows, error, bool) {
				if selected.query == continuityCountQuery && query == continuityFormatQuery {
					return emptyContinuityRows{}, nil, true
				}
				if query == selected.query {
					calls.Add(1)
					return nil, cause, true
				}
				return nil, nil, false
			})
			err := adhoclease.VerifyCommittedIssuerForTest(t.Context(), f.store, db)
			if calls.Load() != 1 {
				t.Fatalf("selected issuer query not reached: %d", calls.Load())
			}
			if !errors.Is(err, cause) {
				t.Errorf("issuer wrapper converted unavailable read to rollback: %v", err)
			}
		})
	}
}

func TestAuthorityReadTransientDeniesEffectWithoutLoss(t *testing.T) {
	cases := []struct {
		name     string
		cause    error
		category string
	}{
		{"busy", renewalCodeError(5), "store_busy"},
		{"locked", renewalCodeError(6), "store_busy"},
		{"extended_busy", renewalCodeError(5 | 2<<8), "store_busy"},
		{"extended_locked", renewalCodeError(6 | 1<<8), "store_busy"},
		{"deadline", context.DeadlineExceeded, "deadline_exceeded"},
		{"canceled", context.Canceled, "context_canceled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			op := operation(t, "fixture_write")
			if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Active); err != nil {
				t.Fatal(err)
			}
			cause := fmt.Errorf("opaque wrapper: %w", tc.cause)
			probe := injectAuthorityRead(t, f, cause, 1)
			callCtx := t.Context()
			if tc.name == "deadline" || tc.name == "canceled" {
				var fire func() error
				callCtx, fire = continuityFailureContext(t, tc.name)
				probe.fire = func() {
					if err := fire(); !errors.Is(err, tc.cause) {
						t.Fatalf("injected cancellation=%v, want %v", err, tc.cause)
					}
				}
			}
			file := filepath.Join(t.TempDir(), "forbidden")
			calls := 0
			err := f.store.WithGrantEffect(callCtx, g, op, adhoclease.Active, func() error {
				calls++
				return os.WriteFile(file, []byte("effect"), 0600)
			})
			assertAuthorityTransient(t, err, g, cause, tc.category)
			if calls != 0 || probe.reads.Load() != 1 || probe.writes.Load() != 0 {
				t.Fatal("failed read admitted or retried effect")
			}
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatal("denied effect created file")
			}
			var state string
			if err := f.db.QueryRow("SELECT state FROM adhoc_operations WHERE operation_id=?", op.ID).Scan(&state); err != nil || state != "pending" {
				t.Fatalf("denial claimed intent: state=%s err=%v", state, err)
			}
			if _, err := f.store.Renew(t.Context(), g); err != nil {
				t.Fatalf("denied read lost valid authority: %v", err)
			}
			if err := f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, func() error { calls++; return nil }); err != nil || calls != 1 {
				t.Fatalf("explicit later admission failed: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestAuthorityReadDefiniteLossDeniesEffect(t *testing.T) {
	for _, kind := range []string{"no_rows", "generation", "identity", "expiry"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			op := operation(t, "fixture_write")
			if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Active); err != nil {
				t.Fatal(err)
			}
			reason := executor.LeaseLossRenewalRefused
			switch kind {
			case "no_rows":
				injectAuthorityRead(t, f, sql.ErrNoRows, 1)
			case "generation":
				if _, err := f.db.Exec("UPDATE adhoc_run_epochs SET generation_counter=generation_counter+1 WHERE run_id=?", g.Run.RunID); err != nil {
					t.Fatal(err)
				}
			case "identity":
				g.OwnerID = "another-owner"
			case "expiry":
				f.clock.Add(int64(g.TTL))
				reason = executor.LeaseLossExpired
			}
			calls := 0
			err := f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Active, func() error { calls++; return nil })
			var lost *executor.LeaseLostError
			if !errors.As(err, &lost) || lost.Loss.Reason != reason || lost.Loss.Lease != g.Run.Lease || calls != 0 {
				t.Fatalf("real authority loss admitted effect or changed reason: calls=%d err=%v", calls, err)
			}
		})
	}
}

func TestAuthorityReadCanceledContextIsTransient(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	for _, deadline := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		category := "context_canceled"
		if deadline {
			cancel()
			ctx, cancel = context.WithDeadline(t.Context(), time.Unix(0, 0))
			category = "deadline_exceeded"
		}
		cancel()
		err := adhoclease.CheckAuthorityForTest(f.store, ctx, g, adhoclease.Active)
		assertAuthorityTransient(t, err, g, ctx.Err(), category)
	}
}

func TestAuthorityReadCallersDenyTransientBeforeMutation(t *testing.T) {
	callers := []struct {
		name string
		task bool
		call func(context.Context, *fixture, adhoclease.Grant) error
	}{
		{"RecordIntent", false, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.RecordIntent(ctx, g, operation(t, "fixture_write"), adhoclease.Active)
		}},
		{"WithGrantEffect", false, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.WithGrantEffect(ctx, g, operation(t, "fixture_write"), adhoclease.Active, func() error { t.Error("effect admitted"); return nil })
		}},
		{"SubmitTerminal", false, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.SubmitTerminal(ctx, g, operation(t, "complete"))
		}},
		{"RequestTaskBinding", true, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			_, err := f.store.RequestTaskBinding(ctx, g, "owner", "store", "actor")
			return err
		}},
		{"ActivateTaskBinding", true, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.ActivateTaskBinding(ctx, g, adhoclease.TaskBinding{})
		}},
		{"FinishTaskBinding", true, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.FinishTaskBinding(ctx, g, adhoclease.TaskBinding{}, operation(t, "release"), nil)
		}},
		{"PrepareRemoteTerminal", true, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.PrepareRemoteTerminal(ctx, g, operation(t, "complete"))
		}},
		{"CheckActiveTaskBinding", true, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.CheckActiveTaskBinding(ctx, g, adhoclease.TaskBinding{})
		}},
		{"AbandonUnadmitted", true, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.AbandonUnadmitted(ctx, g, adhoclease.TaskBinding{}, operation(t, "reserve"))
		}},
		{"BeforeStart", false, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.NewProcessObserver(g).BeforeStart(ctx, "read-probe")
		}},
		{"Started", false, func(ctx context.Context, f *fixture, g adhoclease.Grant) error {
			return f.store.NewProcessObserver(g).Started(ctx, execproc.ProcessIdentity{PID: 1, Group: 1, Nonce: "read-probe", Birth: "identity"})
		}},
	}
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			f := newFixture(t)
			if caller.task {
				f.request.TaskRef = "opaque-task"
			}
			g := f.grant(t)
			cause := renewalCodeError(5)
			probe := injectAuthorityRead(t, f, cause, 1)
			err := caller.call(executor.WithLeaseBinding(t.Context(), g.Binding()), f, g)
			assertAuthorityTransient(t, err, g, cause, "store_busy")
			if probe.reads.Load() != 1 || probe.writes.Load() != 0 {
				t.Fatalf("authority SELECT was not the first database operation: reads=%d writes=%d", probe.reads.Load(), probe.writes.Load())
			}
		})
	}
}

type authorityWorkspaceCounter struct {
	executor.LeaseWorkspaceProvisioner
	calls int
}

func (p *authorityWorkspaceCounter) Cleanup(context.Context, *executor.Workspace) error {
	p.calls++
	return nil
}
func (p *authorityWorkspaceCounter) RecordWorkspaceDisposition(context.Context, *executor.Workspace, string) error {
	p.calls++
	return nil
}
func (p *authorityWorkspaceCounter) RecordWorkspaceRenewal(context.Context, *executor.Workspace, executor.LeaseRef, time.Time) error {
	p.calls++
	return nil
}
func (p *authorityWorkspaceCounter) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	p.calls++
	return &executor.Workspace{}, nil
}

func TestWorkspaceSettlementReadFailureDeniesEffect(t *testing.T) {
	for _, method := range []string{"cleanup", "disposition", "renewal", "provision"} {
		t.Run(method, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
			if err := f.store.SubmitTerminal(ctx, g, operation(t, "complete")); err != nil {
				t.Fatal(err)
			}
			cause := renewalCodeError(5)
			probe := injectAuthorityRead(t, f, cause, 1)
			counter := &authorityWorkspaceCounter{}
			p := f.store.GuardWorkspace(g, counter)
			var err error
			switch method {
			case "cleanup":
				err = p.Cleanup(ctx, &executor.Workspace{})
			case "disposition":
				err = p.RecordWorkspaceDisposition(ctx, &executor.Workspace{}, executor.WorktreeCleanupReady)
			case "renewal":
				err = p.RecordWorkspaceRenewal(ctx, &executor.Workspace{}, g.Run.Lease, time.Now())
			case "provision":
				_, err = p.Provision(ctx, executor.ProvisionOpts{})
			}
			assertAuthorityTransient(t, err, g, cause, "store_busy")
			if counter.calls != 0 || probe.reads.Load() != 1 || probe.writes.Load() != 0 {
				t.Fatalf("transient Active read fell through to settlement admission: calls=%d reads=%d writes=%d", counter.calls, probe.reads.Load(), probe.writes.Load())
			}
		})
	}
}

func TestAuthorityReadUnexpectedFailureRemainsUnavailable(t *testing.T) {
	for _, cause := range []error{renewalCodeError(11), renewalCodeError(14), errors.New("SQLITE_BUSY database is locked")} {
		f := newFixture(t)
		g := f.grant(t)
		probe := injectAuthorityRead(t, f, cause, 1)
		err := f.store.RecordIntent(t.Context(), g, operation(t, "fixture_write"), adhoclease.Active)
		var lost *executor.LeaseLostError
		if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossRenewalUnavailable || lost.Loss.ExecutionID != g.OwnerID || lost.Loss.TaskID != g.TaskRef || lost.Loss.Lease != g.Run.Lease || !errors.Is(err, cause) || executor.IsRenewalTransient(err, g.Binding()) || probe.writes.Load() != 0 {
			t.Fatalf("unexpected authority read failure gained retry permission or lost definite classification: %v", err)
		}
	}
}

func TestGrantEffectAfterFenceRejectsStaleGeneration(t *testing.T) {
	for _, generationOnly := range []bool{false, true} {
		name := "retired"
		if generationOnly {
			name = "generation_only"
		}
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
			positive, late := operation(t, "positive_write"), operation(t, "late_write")
			for _, op := range []adhoclease.Operation{positive, late} {
				if err := f.store.RecordIntent(ctx, g, op, adhoclease.Active); err != nil {
					t.Fatal(err)
				}
			}
			root := t.TempDir()
			if err := f.store.WithGrantEffect(ctx, g, positive, adhoclease.Active, func() error {
				return os.WriteFile(filepath.Join(root, "positive"), []byte("admitted"), 0600)
			}); err != nil {
				t.Fatal(err)
			}
			if err := f.store.Fence(ctx, g); err != nil {
				t.Fatal(err)
			}
			var current bool
			if err := f.db.QueryRow("SELECT generation_counter=? FROM adhoc_run_epochs WHERE run_id=?", g.Run.Lease.Generation, g.Run.RunID).Scan(&current); err != nil || current {
				t.Fatalf("Fence did not advance generation: current=%v err=%v", current, err)
			}
			if generationOnly {
				// Isolate generation from the independent retired-state fence.
				if _, err := f.db.Exec("UPDATE adhoc_grants SET state='active' WHERE lease_token=?", g.Run.Lease.Token); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			forbidden := filepath.Join(root, "forbidden")
			err := f.store.WithGrantEffect(ctx, g, late, adhoclease.Active, func() error {
				calls++
				return os.WriteFile(forbidden, []byte("late mutation"), 0600)
			})
			var lost *executor.LeaseLostError
			if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossRenewalRefused || lost.Loss.Lease != g.Run.Lease || calls != 0 {
				t.Fatalf("stale generation admitted effect after Fence: calls=%d err=%v", calls, err)
			}
			if _, err := os.Stat(forbidden); !os.IsNotExist(err) {
				t.Fatalf("stale generation created physical file after Fence: %v", err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "positive")); err != nil || string(data) != "admitted" {
				t.Fatal("missing physical-write positive control")
			}
		})
	}
}
