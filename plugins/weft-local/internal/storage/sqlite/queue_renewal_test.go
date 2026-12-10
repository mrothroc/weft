package sqlite

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
)

func TestQueueGrantGenerationCarriesRowToken(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"codex", "engine"})
	if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if grant.LeaseToken != grant.RowID || grant.RowID == grant.TaskID {
		t.Fatalf("row token issuance incomplete: %+v", grant)
	}
	gen := reflect.ValueOf(grant).Elem().FieldByName("LeaseGeneration")
	if !gen.IsValid() || gen.String() != "1" {
		t.Fatal("grant lacks positive generation")
	}
}

func TestQueueRenewalReanchorsAndFences(t *testing.T) {
	testExpiredEffectEligibility(t, testQueueRenewalReanchorsAndFences)
}

func testQueueRenewalReanchorsAndFences(t *testing.T, nonManaged bool) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", "/root", []string{"codex", "engine"})
	configureEffectExpiryControl(l, nonManaged)
	now := time.Date(2026, 1, 2, 3, 4, 5, 100, time.UTC)
	l.now = func() time.Time { return now }
	l.leaseDuration = time.Second
	if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: "/root", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	method := reflect.ValueOf(l).MethodByName("RenewLease")
	if !method.IsValid() {
		t.Fatal("holder has no rolling renewal")
	}
	ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
	renew := func() (time.Time, error) {
		t.Helper()
		out := method.Call([]reflect.Value{reflect.ValueOf(t.Context()), reflect.ValueOf(ref)})
		if !out[1].IsNil() {
			return time.Time{}, out[1].Interface().(error)
		}
		return out[0].FieldByName("ExpiresAt").Interface().(time.Time), nil
	}
	now = now.Add(100 * time.Millisecond)
	first, err := renew()
	if err != nil || !first.Equal(now.Add(time.Second)) {
		t.Fatalf("renewal did not reanchor: %v %v", first, err)
	}
	second, err := renew()
	if err != nil || !second.Equal(first) {
		t.Fatalf("extra holder renewal not idempotent: %v %v", second, err)
	}
	now = second
	if _, err := renew(); err == nil {
		t.Fatal("expired holder renewed")
	}
	successor, err := l.LeaseTask(t.Context())
	if !nonManaged {
		assertEffectExpiryHeld(t, s, grant, successor, err)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if successor.RowID != grant.RowID || successor.LeaseGeneration != "2" {
		t.Fatalf("successor generation missing: %+v", successor)
	}
	if _, err := renew(); err == nil {
		t.Fatal("stale generation renewed successor")
	}
}

func TestQueueGrantRefusesCorruptGeneration(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"codex", "engine"})
	if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	// Model a persisted corrupt row; restore CHECK enforcement before acquisition.
	if _, err := s.DB().Exec(`PRAGMA ignore_check_constraints=ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`UPDATE task_queue SET lease_generation=-1`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`PRAGMA ignore_check_constraints=OFF`); err != nil {
		t.Fatal(err)
	}
	if grant, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) || grant != nil {
		t.Fatalf("corrupt negative generation was acquired: %+v %v", grant, err)
	}
}

func TestQueueRenewalDeclineAndTerminalRefusal(t *testing.T) {
	for _, terminal := range []bool{false, true} {
		t.Run(fmt.Sprintf("terminal=%t", terminal), func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", "/root", []string{"codex", "engine"})
			now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := l.ConfigureLeaseClock(time.Second, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: "/root", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ref := executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}
			if _, err = l.RenewLease(t.Context(), ref); err != nil {
				t.Fatal(err)
			}
			if terminal {
				if err = l.UpdateStatus(t.Context(), grant.LeaseToken, queueStatusCompleted); err != nil {
					t.Fatal(err)
				}
			} else if err = l.DeclineLease(t.Context(), ref); err != nil {
				t.Fatal(err)
			}
			if _, err = l.RenewLease(t.Context(), ref); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("inactive grant renewed: %v", err)
			}
			if err = l.DeclineLease(t.Context(), ref); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("inactive grant declined again: %v", err)
			}
			if terminal {
				var owner, status string
				if err = s.DB().QueryRow(`SELECT leased_by,status FROM task_queue WHERE id=?`, ref.Token).Scan(&owner, &status); err != nil {
					t.Fatal(err)
				}
				if owner != "holder" || status != queueStatusCompleted {
					t.Fatal("terminal holder history changed")
				}
			}
		})
	}
}

func TestQueueRefOperationsRejectInvalidAuthority(t *testing.T) {
	for _, tc := range []struct {
		name       string
		statement  string
		generation string
		reason     executor.LeaseLossReason
	}{
		{"owner", `UPDATE task_queue SET leased_by='other'`, "1", executor.LeaseLossOwnerMismatch},
		{"root", `UPDATE task_queue SET project_root='/other'`, "1", executor.LeaseLossOwnerMismatch},
		{"generation", `UPDATE task_queue SET lease_generation=2`, "1", executor.LeaseLossRenewalRefused},
		{"expired", `UPDATE task_queue SET lease_expires_at='2040-01-02T03:04:05.000000000Z'`, "1", executor.LeaseLossExpired},
		{"missing-expiry", `UPDATE task_queue SET lease_expires_at=NULL`, "1", executor.LeaseLossExpired},
		{"invalid-expiry", `UPDATE task_queue SET lease_expires_at='garbage'`, "1", executor.LeaseLossExpired},
		{"zero-generation", "", "0", executor.LeaseLossRenewalRefused},
		{"noncanonical-generation", "", "01", executor.LeaseLossRenewalRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", "/root", []string{"codex", "engine"})
			now := time.Date(2040, 1, 2, 3, 4, 5, 0, time.UTC)
			if err := l.ConfigureLeaseClock(time.Second, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", ProjectRoot: "/root", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if tc.statement != "" {
				if _, err = s.DB().Exec(tc.statement); err != nil {
					t.Fatal(err)
				}
			}
			ref := executor.LeaseRef{Token: grant.RowID, Generation: tc.generation}
			ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{ExecutionID: "run", TaskID: "task", Lease: ref})
			if reason, err := l.CheckLeaseRef(ctx, ref); err != nil || reason != tc.reason {
				t.Fatalf("ref check reason=%s err=%v", reason, err)
			}
			_, err = l.RenewLease(ctx, ref)
			var loss *executor.LeaseLostError
			if !errors.As(err, &loss) || loss.Loss.Reason != tc.reason || loss.Loss.Lease != ref || loss.Loss.TaskID != "task" {
				t.Fatalf("renewal refusal lost identity/reason: %v", err)
			}
			if err = l.DeclineLease(ctx, ref); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("invalid authority declined: %v", err)
			}
		})
	}
}

func TestQueueRenewalRejectsTaskIDTokenAndCancelledHolder(t *testing.T) {
	s := newTestStore(t)
	l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"codex", "engine"})
	if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	grant, err := l.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.RenewLease(t.Context(), executor.LeaseRef{Token: grant.TaskID, Generation: grant.LeaseGeneration}); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("provider fell back from row UUID to task ID: %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = l.RenewLease(cancelled, executor.LeaseRef{Token: grant.RowID, Generation: grant.LeaseGeneration}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled holder renewed: %v", err)
	}
}

func TestQueueGrantGenerationOverflowBoundary(t *testing.T) {
	for _, initial := range []int64{math.MaxInt64 - 1, math.MaxInt64} {
		t.Run(fmt.Sprint(initial), func(t *testing.T) {
			s := newTestStore(t)
			l := NewSQLiteTaskLeaser(s.DB(), "holder", []string{"codex", "engine"})
			now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			l.now = func() time.Time { return now }
			if err := l.Enqueue(t.Context(), QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "task", RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().Exec(`UPDATE task_queue SET lease_generation=?`, initial); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(t.Context())
			if initial == math.MaxInt64 {
				if !errors.Is(err, ErrQueueEmpty) || grant != nil {
					t.Fatalf("LeaseTask overflow guard failed: grant=%+v err=%v", grant, err)
				}
				return
			}
			if err != nil || grant.LeaseGeneration != fmt.Sprint(int64(math.MaxInt64)) {
				t.Fatalf("LeaseTask lost final valid generation: grant=%+v err=%v", grant, err)
			}
			now = now.Add(2 * defaultQueueLeaseDuration)
			if grant, err := l.LeaseTask(t.Context()); !errors.Is(err, ErrQueueEmpty) || grant != nil {
				t.Fatalf("LeaseTask overflow guard failed on expired regrant: grant=%+v err=%v", grant, err)
			}
		})
	}
}
