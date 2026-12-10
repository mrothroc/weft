package dispatch

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
)

func TestAttachAdmissionProjection(t *testing.T) {
	for _, shape := range []string{"enqueue", "redispatch"} {
		for _, mode := range []string{"current", "cancelled", "corrupt"} {
			t.Run(shape+"/"+mode, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "journal.db")
				s := NewService(Deps{ProjectRoot: t.TempDir(), AdmissionJournal: admissionstore.New(path), Enqueuer: &admissionQueue{}, ProcessResolver: fixtureresolver.New(t)})
				p, err := s.PrepareEnqueue(t.Context(), EnqueueInput{TaskID: "task", Prompt: "frozen", Executor: "engine", Workflow: "simple-pipeline"}, ConfigSnapshot{})
				if err != nil {
					t.Fatal(err)
				}
				r := p.admission
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := db.Close(); err != nil {
						t.Error(err)
					}
				})
				state := `{"Generation":7,"Effects":{}}`
				if mode == "corrupt" {
					state = "broken-json"
				}
				if _, err := db.Exec(`UPDATE dispatch_enqueue_submissions SET state=?, operation_key='operation', provider_admission_key='provider' WHERE run_id=?`, state, r.Run.RunID); err != nil {
					t.Fatal(err)
				}
				r.Key, r.ProviderAdmissionKey = "operation", "provider"
				r.Run.DispatchedAt = time.Date(2026, 10, 24, 1, 2, 3, 0, time.UTC)
				r.ObservedRecoveryGeneration = 3
				enqueue := &PreparedEnqueue{outcome: EnqueueOutcome{AdmissionKey: "old", RunID: "old"}}
				redispatch := &PreparedRedispatch{outcome: RedispatchOutcome{AdmissionKey: "old", RunID: "old"}}
				to := admissionDestination{&enqueue.admission, &enqueue.request, &enqueue.outcome.AdmissionKey, &enqueue.outcome.RunID, &enqueue.outcome.DispatchedAt}
				if shape == "redispatch" {
					to = admissionDestination{&redispatch.admission, &redispatch.request, &redispatch.outcome.AdmissionKey, &redispatch.outcome.RunID, &redispatch.outcome.DispatchedAt}
				}
				before := *to.record
				beforeRequest := *to.request
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if mode == "cancelled" {
					cancel()
				}
				err = attachAdmission(ctx, s, r, to)
				if mode == "cancelled" {
					if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(*to.record, before) || !reflect.DeepEqual(*to.request, beforeRequest) || *to.key != "old" || *to.runID != "old" || !to.dispatchedAt.IsZero() {
						t.Fatalf("cancelled attachment mutated destinations or swallowed cancellation: %v %+v", err, to)
					}
					return
				}
				if err != nil {
					t.Fatalf("attachment must defer non-cancellation recovery refusal: %v", err)
				}
				wantGeneration := int64(7)
				if mode == "corrupt" {
					wantGeneration = 3
				}
				if to.record.ObservedRecoveryGeneration != wantGeneration {
					t.Fatalf("generation=%d, want %d", to.record.ObservedRecoveryGeneration, wantGeneration)
				}
				r.ObservedRecoveryGeneration = wantGeneration
				if !reflect.DeepEqual(*to.record, r) || to.request.Run != r.Run || to.request.AdmissionKey != "provider" || *to.key != "operation" || *to.runID != r.Run.RunID || *to.dispatchedAt != r.Run.DispatchedAt {
					t.Fatalf("attachment projection lost identity: record=%+v request=%+v key=%s run=%s time=%s", *to.record, *to.request, *to.key, *to.runID, *to.dispatchedAt)
				}
				if mode == "corrupt" {
					if _, err := s.journal().ReadSubmission(t.Context(), *to.record); err == nil {
						t.Fatal("corrupt record became readable")
					}
				}
			})
		}
	}
}
