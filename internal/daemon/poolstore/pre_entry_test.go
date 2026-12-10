package poolstore

import (
	"encoding/json"
	"errors"

	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func acquirePruneOffer(t *testing.T, s *Store, worker, key string) Offer {
	t.Helper()
	reg := testRegistration(s.root, worker, 1)
	registerPoolWorker(t, s, reg)
	req := offerRequest(reg, key)
	req.TTL = time.Second
	offer, err := s.AcquireNext(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return offer
}

func enqueuePruneOffer(t *testing.T, s *Store, id string) Offer {
	t.Helper()
	enqueueRouted(t, s, id, "local", "engine", 1)
	return acquirePruneOffer(t, s, "first", "offer")
}

func abortPruneOffer(t *testing.T, s *Store, ref ExecutionRef) {
	t.Helper()
	if err := s.Abort(t.Context(), AbortRequest{ExecutionRef: ref, OperationKey: "abort"}); err != nil {
		t.Fatal(err)
	}
}

func ackPruneOffer(t *testing.T, s *Store, ref ExecutionRef) {
	t.Helper()
	if err := s.AckExecution(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
}

func beginPruneOperation(t *testing.T, s *Store, ref ExecutionRef) {
	t.Helper()
	if _, err := s.BeginExecutionEffect(t.Context(), OperationRequest{
		RowKey: ref.Binding.Lease.Token, Kind: "prune-test", Key: "effect", Execution: &ref,
	}, 0, false); err != nil {
		t.Fatal(err)
	}
}

func TestPreEntryDecisionEligibility(t *testing.T) {
	for _, name := range []string{"retired", "expired", "entered", "terminal-hold", "launch", "live", "unsettled", "wrong-token", "grant-token", "wrong-run", "wrong-generation"} {
		t.Run(name, func(t *testing.T) {
			root := projectRoot(t)
			now := testTime
			s := openPool(t, root, func() time.Time { return now })
			offer := enqueuePruneOffer(t, s, "pre-entry")
			record := pruneStoreRecord(t, s, offer)
			execution := offer.ExecutionRef(root)
			switch name {
			case "entered":
				ackPruneOffer(t, s, execution)
				now = now.Add(time.Second)
			case "terminal-hold":
				settleUnknown(t, s, execution)
			case "launch":
				pending, _, _ := processLaunches(execution)
				recordLaunch(t, s, execution, pending, nil, false)
				abortPruneOffer(t, s, execution)
			case "unsettled":
				beginPruneOperation(t, s, execution)
				now = now.Add(time.Second)
			case "expired":
				now = now.Add(time.Second)
			case "live":
			default:
				abortPruneOffer(t, s, execution)
			}
			switch name {
			case "wrong-token":
				record.LeaseToken += "-other"
			case "grant-token":
				record.LeaseToken = offer.Grant.LeaseToken
			case "wrong-run":
				record.RunID = enqueueRouted(t, s, "other-run", "local", "engine", 1).RunID
			case "wrong-generation":
				record.LeaseGeneration = "2"
			}
			ref, _ := record.LeaseReference()
			want := name == "retired" || name == "expired"
			d, proven, err := s.PreEntryDecision(t.Context(), ref, record.RunID, root, record.RootDir)
			if err != nil || proven != want {
				t.Fatalf("pre-entry proven = %v, error = %v, want proven %v", proven, err, want)
			}
			pending, found, err := s.PendingPreEntryDecision(t.Context(), ref, record.RunID, record.RootDir)
			if err != nil || found != want || pending != d {
				t.Fatalf("pending decision found = %v, matches = %v, error = %v", found, pending == d, err)
			}
		})
	}
}

func TestPreEntryDecisionReplayAndConsume(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, func() time.Time { return testTime })
	offer := enqueuePruneOffer(t, s, "replay")
	execution := offer.ExecutionRef(root)
	abortPruneOffer(t, s, execution)
	grant, err := s.GetGrant(t.Context(), offer.Run.RunID, offer.Grant.Generation)
	if err != nil {
		t.Fatal(err)
	}
	record := pruneStoreRecord(t, s, offer)
	ref, _ := record.LeaseReference()
	runID, path := record.RunID, record.RootDir
	d, proven, err := s.PreEntryDecision(t.Context(), ref, runID, root, path)
	if err != nil || !proven {
		t.Fatalf("pre-entry proven = %v, error = %v", proven, err)
	}
	var keyMatches bool
	if err := s.db.QueryRowContext(t.Context(), `SELECT lease_token=? FROM pool_external_effect_pre_entry_decisions
		WHERE run_id=? AND generation=?`, grant.LeaseToken, runID, grant.Generation).Scan(&keyMatches); err != nil || !keyMatches {
		t.Fatalf("decision storage key matches grant = %v, error = %v", keyMatches, err)
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(d.grantJSON), &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"run_id": runID, "lease_token": grant.LeaseToken, "generation": float64(grant.Generation),
		"worker_id": grant.WorkerID, "session_instance": grant.SessionInstance, "project_root": root,
		"expires_at": grant.ExpiresAt, "retired_at": grant.RetiredAt,
	}
	if len(fields) != len(want) {
		t.Fatalf("grant tuple has %d fields, want %d", len(fields), len(want))
	}
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("grant tuple field %q differs from retired grant", key)
		}
	}
	if got, found, err := s.PreEntryDecision(t.Context(), ref, runID, root, path); err != nil || !found || got != d {
		t.Fatalf("idempotent replay found = %v, matches = %v, error = %v", found, got == d, err)
	}
	if _, _, err := s.PreEntryDecision(t.Context(), ref, runID, root, path+"-other"); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting path error = %v, want ErrConflict", err)
	}
	// Deliberately corrupt the stored tuple to exercise conflicting proof replay.
	if _, err := s.db.ExecContext(t.Context(), `UPDATE pool_grants SET worker_id='changed' WHERE run_id=?`, runID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.PreEntryDecision(t.Context(), ref, runID, root, path); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting grant error = %v, want ErrConflict", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openPool(t, root, nil)
	if got, found, err := reopened.PendingPreEntryDecision(t.Context(), ref, runID, path); err != nil || !found || got != d {
		t.Fatalf("reopened decision found = %v, matches = %v, error = %v", found, got == d, err)
	}
	wrongRef := executor.LeaseRef{Token: grant.LeaseToken, Generation: ref.Generation}
	if _, found, err := reopened.PendingPreEntryDecision(t.Context(), wrongRef, runID, path); err != nil || found {
		t.Fatalf("private credential found pending proof = %v, error = %v", found, err)
	}
	if consumed, err := reopened.ConsumePreEntryDecision(t.Context(), wrongRef, runID, d); err != nil || consumed {
		t.Fatalf("private credential consumed pending proof = %v, error = %v", consumed, err)
	}
	if consumed, err := reopened.ConsumePreEntryDecision(t.Context(), ref, "other-run", d); err != nil || consumed {
		t.Fatalf("wrong run consumed pending proof = %v, error = %v", consumed, err)
	}
	changed := d
	changed.grantJSON = `{}`
	if consumed, err := reopened.ConsumePreEntryDecision(t.Context(), ref, runID, changed); err != nil || consumed {
		t.Fatalf("inexact consume = %v, %v", consumed, err)
	}
	for _, want := range []bool{true, false} {
		if consumed, err := reopened.ConsumePreEntryDecision(t.Context(), ref, runID, d); err != nil || consumed != want {
			t.Fatalf("consume = %v, %v, want %v", consumed, err, want)
		}
	}
}
