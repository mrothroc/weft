//go:build darwin || linux

package adhoclease_test

import (
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

const (
	removeRecoveryObservation = `DELETE FROM adhoc_operations WHERE kind='recovery_observation'`
	recoveredDrainPhase       = `SELECT phase FROM adhoc_execution_drains WHERE execution_id='execution-1'`
)

var recoveredDrainCases = []struct {
	name     string
	mutation string
}{
	{name: "confirmed"},
	{name: "no-observation", mutation: removeRecoveryObservation},
	// A refused operation does not trigger the separate pending-operation count.
	{name: "refused-observation", mutation: `UPDATE adhoc_operations SET state='refused',receipt=NULL,confirmed_at=NULL WHERE kind='recovery_observation'`},
	{name: "other-execution", mutation: `UPDATE adhoc_execution_drains SET execution_id='other-execution' WHERE execution_id='execution-1'`},
}

func newSettledFencedDrain(t *testing.T) (*fixture, adhoclease.Grant) {
	t.Helper()
	f := newFixture(t)
	f.request.TaskRef = "subject"
	g := f.grant(t)
	binding, err := f.store.RequestTaskBinding(t.Context(), g, "provider", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	adhoclease.SettleFencedDrainForTest(t, f.store, g, binding)
	return f, g
}

func mutateRecoveredDrain(t *testing.T, f *fixture, mutation string) {
	t.Helper()
	if mutation == "" {
		return
	}
	if _, err := f.db.ExecContext(t.Context(), mutation); err != nil {
		t.Fatal(err)
	}
}

func TestMaintenanceQuiescenceRecoveredFencedDrain(t *testing.T) {
	for _, tc := range recoveredDrainCases {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newSettledFencedDrain(t)
			mutateRecoveredDrain(t, f, tc.mutation)
			if tc.mutation == "" {
				observeClear(t, f)
				return
			}
			called := false
			err := adhoclease.WithMaintenanceQuiescence(t.Context(), f.config, func(adhoclease.MaintenanceQuiescence) error {
				called = true
				return nil
			})
			quiescenceReason(t, err, "drain_unproven")
			if called {
				t.Fatal("unproven drain was certified clear")
			}
		})
	}
}

func TestOriginEnrollmentRecoveredFencedDrain(t *testing.T) {
	for _, tc := range recoveredDrainCases {
		t.Run(tc.name, func(t *testing.T) {
			settled, _ := newSettledFencedDrain(t)
			f := newUnopenedFixture(t, true)
			copySettledDrainHistory(t, f, settled)
			mutateRecoveredDrain(t, f, tc.mutation)

			store, err := adhoclease.Open(t.Context(), f.config)
			f.store = store
			if tc.mutation != "" {
				if store != nil || err == nil || !strings.Contains(err.Error(), "drain with the previous host") {
					t.Fatalf("want legacy drain refusal, got store=%t, err=%v", store != nil, err)
				}
				return
			}
			if err != nil || store == nil {
				t.Fatalf("enroll retired origin with an observed drain: store=%t, err=%v", store != nil, err)
			}
			var phase string
			if err := f.db.QueryRowContext(t.Context(), recoveredDrainPhase).Scan(&phase); err != nil || phase != "unknown" {
				t.Fatalf("enrollment stored drain phase %q, want unknown: %v", phase, err)
			}
			var processesDrained bool
			if err := f.db.QueryRowContext(t.Context(), `SELECT json_extract(CAST(value AS TEXT),'$.processes_drained')
				FROM _dispatch_admission_meta WHERE key='legacy_origin_enrollment'`).Scan(&processesDrained); err != nil || !processesDrained {
				t.Fatalf("origin audit did not attest the drain: %v", err)
			}
		})
	}
}

// Project the retired acquisition onto the pre-enrollment schema to exercise
// the production origin opener with the same historical evidence.
func copySettledDrainHistory(t *testing.T, dest, settled *fixture) {
	t.Helper()
	ctx := t.Context()
	conn, err := dest.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `ATTACH DATABASE ? AS settled`, settled.config.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `
		INSERT INTO adhoc_run_epochs SELECT * FROM settled.adhoc_run_epochs;
		INSERT INTO adhoc_grants
			SELECT lease_token,authority_id,run_id,attempt,generation,owner_id,source_root,task_ref,state,
				granted_at,expires_at,ttl_ns,cadence_ns,terminal_operation_id FROM settled.adhoc_grants;
		INSERT INTO adhoc_task_bindings SELECT * FROM settled.adhoc_task_bindings;
		INSERT INTO adhoc_execution_drains SELECT * FROM settled.adhoc_execution_drains;
		INSERT INTO adhoc_operations SELECT * FROM settled.adhoc_operations;
		DETACH DATABASE settled;
	`); err != nil {
		t.Fatal(err)
	}
}

func TestAcquireSameRunRecoveredFencedDrain(t *testing.T) {
	for _, tc := range recoveredDrainCases {
		t.Run(tc.name, func(t *testing.T) {
			f, old := newSettledFencedDrain(t)
			mutateRecoveredDrain(t, f, tc.mutation)
			next, err := f.store.Acquire(t.Context(), f.request)
			if tc.mutation != "" {
				if !errors.Is(err, adhoclease.ErrConflict) {
					t.Fatalf("want admission conflict, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("acquire next attempt after observed drain: %v", err)
			}
			if next.Run.Attempt != old.Run.Attempt+1 || next.Run.Lease.Generation == old.Run.Lease.Generation {
				t.Fatalf("acquire did not issue a fresh attempt and generation: %d/%s -> %d/%s",
					old.Run.Attempt, old.Run.Lease.Generation, next.Run.Attempt, next.Run.Lease.Generation)
			}
		})
	}
	t.Run("raw-not-started", func(t *testing.T) {
		f, _ := newSettledFencedDrain(t)
		mutateRecoveredDrain(t, f, removeRecoveryObservation)
		mutateRecoveredDrain(t, f, `UPDATE adhoc_execution_drains SET phase='not_started',drain_receipt=NULL WHERE execution_id='execution-1'`)
		if _, err := f.store.Acquire(t.Context(), f.request); !errors.Is(err, adhoclease.ErrConflict) {
			t.Fatalf("raw not_started admitted a new execution: %v", err)
		}
	})
}
