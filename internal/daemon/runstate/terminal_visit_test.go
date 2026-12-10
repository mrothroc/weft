package runstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
)

func TestPrepareTerminalVisit(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	w := testWriter(t, New(filepath.Join(t.TempDir(), "daemon.db")), testContext())
	apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
	apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha", Anchor: "alpha"})
	apply(t, w, 2, executor.RunStateMutation{Kind: "observe_session", Visit: 1, Session: executor.AffinitySession{Engine: "fixture", SessionID: "author-session"}})
	// Baseline-decodable witness: the old writer rejects this missing operation.
	var mutation executor.RunStateMutation
	if err := json.Unmarshal([]byte(`{"kind":"prepare_terminal","visit":1,"termination":{"kind":"escalate","reason":"revision budget exhausted"}}`), &mutation); err != nil {
		t.Fatal(err)
	}
	apply(t, w, 3, mutation)
	state, err := w.Load(t.Context(), "run-a")
	if err != nil {
		t.Fatal(err)
	}
	v := state.StageVisits[0]
	if v.Status != "aborted" || v.Session.SessionID != "author-session" || v.Output.Content != "" {
		t.Fatalf("incorrect interrupted visit: %+v", v)
	}
	if state.AffinitySessions["alpha"].SessionID != "author-session" {
		t.Fatal("lost author affinity")
	}
}

func TestPrepareTerminalVisitRefusesInvalidAuthorityAndOutcome(t *testing.T) {
	for _, reason := range []string{"complete", "stale", "denied"} {
		t.Run(reason, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			c := testContext()
			w := testWriter(t, New(filepath.Join(t.TempDir(), "daemon.db")), c)
			apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
			apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
			ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID})
			revision := uint64(2)
			kind := executor.TerminalReportEscalate
			if reason == "stale" {
				revision = 1
			}
			if reason == "complete" {
				kind = executor.TerminalReportComplete
			}
			denied := errors.New("authority expired")
			if reason == "denied" {
				w.authority = executor.MutationAuthorityFunc(func(context.Context, executor.RunStateOperation, executor.RunStateCommit) error { return denied })
			}
			_, err := w.Apply(ctx, revision, executor.RunStateMutation{Kind: "prepare_terminal", Visit: 1, Termination: &executor.RunStateTermination{Kind: kind, Reason: "interrupted"}})
			if err == nil {
				t.Fatal("invalid terminal closure accepted")
			}
			state, err := w.Load(ctx, c.Run.RunID)
			if err != nil || state.Revision != 2 || state.StageVisits[0].Status != "in_flight" {
				t.Fatalf("refusal changed evidence: %+v %v", state, err)
			}
		})
	}
}

func TestTerminalDiagnosticRoundTripAndBounds(t *testing.T) {
	for _, message := range []string{"original failure", strings.Repeat("x", executor.FailureMessageLimit), strings.Repeat("x", executor.FailureMessageLimit+1), string([]byte{255})} {
		t.Run(fmt.Sprintf("bytes-%d", len(message)), func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			store := New(filepath.Join(t.TempDir(), "daemon.db"))
			w := testWriter(t, store, testContext())
			apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
			apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
			diagnostic := &executor.RunStateTermination{Kind: executor.TerminalReportEscalate, Reason: "NATIVE_OUTPUT_INVALID", Message: message}
			c, _ := w.ExecutionContext(t.Context())
			ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: c.Run, Lease: c.Run.Lease, TaskID: c.Subject.TaskRef, ExecutionID: c.ExecutionID})
			_, err := w.Apply(ctx, 2, executor.RunStateMutation{Kind: "prepare_terminal", Visit: 1, Termination: diagnostic})
			invalid := len(message) > executor.FailureMessageLimit || !utf8.ValidString(message)
			if invalid {
				if err == nil {
					t.Fatal("invalid diagnostic persisted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			reopened, err := w.Load(t.Context(), "run-a")
			if err != nil {
				t.Fatal(err)
			}
			if reopened.StageVisits[0].Termination.Message != message {
				t.Fatal("message lost on reopen")
			}
		})
	}
}

func TestInspectEngineFailureReadsMessageWithReadableReason(t *testing.T) {
	for _, reason := range []string{
		"ENGINE_CRASH: stderr_tail (truncated): recorded session...",
		executor.EscalationReasonEngineCrash,
	} {
		t.Run(reason, func(t *testing.T) {
			store := New(filepath.Join(t.TempDir(), "daemon.db"))
			c := testContext()
			w := testWriter(t, store, c)
			apply(t, w, 0, executor.RunStateMutation{Kind: "init"})
			apply(t, w, 1, executor.RunStateMutation{Kind: "begin_visit", Stage: "alpha"})
			termination := executor.RunStateTermination{
				Kind: executor.TerminalReportFail, Reason: reason, Message: "recorded session unavailable", MessageTruncated: true,
			}
			apply(t, w, 2, executor.RunStateMutation{Kind: "prepare_terminal", Visit: 1, Termination: &termination})
			attempt, diagnostic, err := store.InspectEngineFailure(t.Context(), c.Run.RunID)
			want := executor.FailureDiagnostic{Reason: executor.EscalationReasonEngineCrash, Message: termination.Message, MessageTruncated: true}
			if err != nil || attempt != c.Run.Attempt || diagnostic == nil || *diagnostic != want {
				t.Fatalf("inspected attempt=%d diagnostic=%+v err=%v", attempt, diagnostic, err)
			}
		})
	}
}
