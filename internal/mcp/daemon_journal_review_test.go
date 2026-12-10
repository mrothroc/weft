package mcp_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

type settlementFaultQueue struct{ *dispatchEffectJournal }

func (q settlementFaultQueue) SubmitTask(ctx context.Context, r mcp.EnqueueRequest) error {
	if e := q.dispatchEffectJournal.SubmitTask(ctx, r); e != nil {
		return e
	}
	db, e := sql.Open("sqlite", filepath.Join(q.root, ".weft", "daemon.db"))
	if e != nil {
		return e
	}
	defer func() { _ = db.Close() }()
	_, e = db.Exec("CREATE TRIGGER fail_settlement BEFORE UPDATE ON dispatch_enqueue_attempts BEGIN SELECT RAISE(ABORT,'lost host settlement'); END")
	return e
}
func TestMCPAcceptedWithSettlementErrorKeepsAcceptance(t *testing.T) {
	for _, action := range []string{"enqueue", "redispatch"} {
		t.Run(action, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			deps := h.deps()
			queue := settlementFaultQueue{h}
			deps.Enqueuer = queue
			deps.LocalEnqueuer = queue
			result := h.call(t.Context(), deps, dispatchEffectArgs(action))
			var fields map[string]any
			if e := json.Unmarshal([]byte(daemonResultText(t, result)), &fields); e != nil {
				t.Fatal(e)
			}
			if !result.IsError || fields["submission_outcome"] != "accepted" || fields["status"] != "submission_accepted_settlement_pending" || !strings.Contains(fields["hint"].(string), "same admission_key") {
				t.Fatalf("acceptance misreported: %v", fields)
			}
			assertJournalCorrelation(t, fields)
			if len(h.endIDs) != 0 {
				t.Fatal("accepted session abandoned")
			}
			for _, effect := range h.effects {
				if effect == "restore" {
					t.Fatal("accepted work compensated")
				}
			}
		})
	}
}
func assertJournalCorrelation(t *testing.T, fields map[string]any) {
	t.Helper()
	for _, key := range []string{"admission_key", "run_id", "session_id"} {
		if v, ok := fields[key].(string); !ok || v == "" {
			t.Fatalf("missing %s: %v", key, fields)
		}
	}
}
func TestMCPOccurrenceRecoveryStatusPreservesDisposition(t *testing.T) {
	for _, tc := range []struct{ action, stage, outcome string }{{"redispatch", "reopen", "unknown"}, {"redispatch", "restore", "rejected"}, {"redispatch", "end", "rejected"}, {"redispatch", "resolve", "accepted"}, {"enqueue", "end", "rejected"}} {
		t.Run(tc.action+"/"+tc.stage, func(t *testing.T) {
			h := newDispatchEffectJournal(t)
			if tc.stage == "resolve" {
				h.fail[tc.stage] = errors.New("effect acknowledgement lost")
			} else {
				kind := tc.stage
				if kind == "end" {
					kind = "abandon"
				}
				h.lostKind, h.lostCause = kind, errors.New("effect acknowledgement lost")
			}
			if tc.outcome == "rejected" {
				h.fail["submit"] = &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: errors.New("definitely rejected")}
			}
			args := dispatchEffectArgs(tc.action)
			result := h.call(t.Context(), h.deps(), args)
			var fields map[string]any
			if e := json.Unmarshal([]byte(daemonResultText(t, result)), &fields); e != nil {
				t.Fatal(e)
			}
			wantStatus := "occurrence_needs_operator_recovery"
			if tc.stage != "resolve" {
				wantStatus = "submission_unknown"
				if tc.outcome == "rejected" {
					wantStatus = tc.action + "_rejected"
				}
			}
			// Exact reconciliation state machine: lost provider replies remain retryable; only unresolved atomic settlement retains the recovery status.
			if !result.IsError || fields["status"] != wantStatus || fields["submission_outcome"] != tc.outcome {
				t.Fatalf("recovery status/disposition lost: %v", fields)
			}
			assertJournalCorrelation(t, fields)
			hint, _ := fields["hint"].(string)
			// Exact reconciliation state machine: manual recovery guidance is retained for unresolved local resolution and unknown exposure, not required for proven rejection.
			if (tc.stage == "resolve" || tc.outcome == "unknown") && (!strings.Contains(hint, "weft dispatch-recovery") || !strings.Contains(hint, "same admission_key")) {
				t.Fatal("missing supported remedy", fields)
			}
			if tc.stage != "resolve" {
				beforeReads := h.reads
				h.fail["submit"] = nil
				args["admission_key"] = fields["admission_key"]
				replay := h.call(t.Context(), h.deps(), args)
				var settled map[string]any
				if e := json.Unmarshal([]byte(daemonResultText(t, replay)), &settled); e != nil {
					t.Fatal(e)
				}
				calls, ends := 1, 0
				terminal := tc.action == "enqueue" && tc.outcome == "rejected"
				wantOutcome := "accepted"
				if tc.outcome == "rejected" {
					calls, ends = 2, 1
				}
				if terminal {
					calls = 1
					wantOutcome = "rejected"
				}
				// Exact reconciliation state machine: read the committed lifecycle receipt and advance without repeating its effect.
				if replay.IsError != terminal || settled["submission_outcome"] != wantOutcome || h.reads <= beforeReads || h.enqueues != calls || len(h.endIDs) != ends || settled["admission_key"] != fields["admission_key"] {
					t.Fatalf("receipt reconciliation=%v effects=%v calls=%d reads=%d", settled, h.effects, h.enqueues, h.reads)
				}
				// Exact reconciliation state machine: only a fully rejected redispatch rotates candidates; rejected enqueue keys remain terminal.
				if (tc.outcome == "unknown" || terminal) && (settled["run_id"] != fields["run_id"] || settled["session_id"] != fields["session_id"]) || tc.outcome == "rejected" && !terminal && (settled["run_id"] == fields["run_id"] || settled["session_id"] == fields["session_id"]) {
					t.Fatalf("candidate lineage changed: before=%v after=%v", fields, settled)
				}
			}

		})
	}
}
