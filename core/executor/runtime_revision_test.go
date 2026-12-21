package executor

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// TestInjectRevisionInfo_PureFunction verifies that the pure-function form
// produces the same revision JSON the receiver method used to produce, for
// the JSON-spec, text-fallback, and empty-findings paths.
func TestInjectRevisionInfo_PureFunction(t *testing.T) {
	t.Run("empty_findings_returns_spec_unchanged", func(t *testing.T) {
		spec := json.RawMessage(`{"title":"x"}`)
		got := injectRevisionInfo(1, nil, nil, spec, "structural")
		if string(got) != string(spec) {
			t.Fatalf("expected spec unchanged, got %s", got)
		}
	})

	t.Run("json_spec_gets_revision_block", func(t *testing.T) {
		spec := json.RawMessage(`{"title":"x"}`)
		findings := []gate.Violation{
			{Type: "correctness", Description: "missing nil check", Severity: "critical"},
		}
		priorOut := &gate.StageOutput{Stage: "execute", Data: "prior code v0"}

		got := injectRevisionInfo(2, findings, priorOut, spec, "behavioral")

		var out map[string]any
		if err := json.Unmarshal(got, &out); err != nil {
			t.Fatalf("expected valid JSON output, got err=%v body=%s", err, got)
		}
		rev, ok := out["revision"].(map[string]any)
		if !ok {
			t.Fatalf("expected revision object in output: %s", got)
		}
		if rev["gate_name"] != "behavioral" {
			t.Fatalf("expected gate_name=behavioral, got %#v", rev["gate_name"])
		}
		if attempt, ok := rev["attempt"].(float64); !ok || int(attempt) != 2 {
			t.Fatalf("expected attempt=2, got %#v", rev["attempt"])
		}
		findingsOut, ok := rev["findings"].([]any)
		if !ok || len(findingsOut) != 1 {
			t.Fatalf("expected 1 finding, got %#v", rev["findings"])
		}
		f0 := findingsOut[0].(map[string]any)
		if f0["message"] != "missing nil check" {
			t.Fatalf("expected message='missing nil check', got %#v", f0["message"])
		}
		if f0["category"] != "correctness" {
			t.Fatalf("expected category='correctness', got %#v", f0["category"])
		}
		if !strings.Contains(rev["prior_output_summary"].(string), "prior code v0") {
			t.Fatalf("expected prior_output_summary to include 'prior code v0', got %#v", rev["prior_output_summary"])
		}
	})

	t.Run("non_json_spec_gets_text_preamble", func(t *testing.T) {
		spec := json.RawMessage("not valid JSON spec body")
		findings := []gate.Violation{
			{Type: "correctness", Description: "broken thing", Severity: "high"},
		}
		got := injectRevisionInfo(3, findings, nil, spec, "structural")
		s := string(got)
		if !strings.Contains(s, "REVISION (attempt 3, gate: structural)") {
			t.Fatalf("expected text preamble with attempt+gate, got %s", s)
		}
		if !strings.Contains(s, "broken thing") {
			t.Fatalf("expected finding description in preamble, got %s", s)
		}
		if !strings.HasSuffix(s, "not valid JSON spec body") {
			t.Fatalf("expected original spec preserved at end, got %s", s)
		}
	})
}

// TestInjectRevisionInfo_NoDataRace exercises the production locking pattern
// (snapshot+mutate r.lease.TaskSpec under r.mu.Lock) concurrently with
// buildEscalationEvent, which reads r.lease.TaskSpec under r.mu.RLock. With
// the prior buggy code (which released the read lock before mutating
// r.lease.TaskSpec inside injectRevisionInfo), -race trips here. With the
// pure-function fix, the locks form a coherent reader/writer pair and -race
// stays clean.
//
// Acceptance criterion: `go test -race ./core/executor/...` exits zero with
// this test included.
func TestInjectRevisionInfo_NoDataRace(t *testing.T) {
	lease := newTestLease()
	rt := NewRunnerRuntime(lease, &stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, &stubTaskSource{})

	// Pre-populate state that the writer goroutine will read under the
	// lock (lastFindings, lastGateName, lastOutput) — same shape the
	// rejection branch in Run() would have set after gate evaluation.
	rt.mu.Lock()
	rt.lastFindings = []gate.Violation{
		{Type: "correctness", Description: "race-test finding", Severity: "high"},
	}
	rt.lastGateName = "structural"
	rt.lastOutput = &gate.StageOutput{Stage: "execute", Data: "prior race-test output"}
	rt.mu.Unlock()

	const iterations = 500
	var stop atomic.Bool
	var wg sync.WaitGroup

	// Writer goroutine: replays the production code path from runtime.go
	// for attempt > 0 — snapshot+inject+assign under r.mu.Lock.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iterations; i++ {
			rt.mu.Lock()
			findings := rt.lastFindings
			priorOut := rt.lastOutput
			rt.lease.TaskSpec = injectRevisionInfo(i+1, findings, priorOut, rt.lease.TaskSpec, rt.lastGateName)
			rt.mu.Unlock()
		}
		stop.Store(true)
	}()

	// Reader goroutine: hammer buildEscalationEvent, which reads
	// r.lease.TaskSpec under r.mu.RLock. This is the path that triggered
	// the original race detector report in production code review.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			ev := rt.buildEscalationEvent(t.Context(), "RACE_TEST")
			// Touch the field so the compiler cannot elide the read.
			if len(ev.TaskSpec) == 0 {
				t.Errorf("escalation event TaskSpec unexpectedly empty")
				return
			}
		}
	}()

	// Safety bound — the test should complete well within this.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("race-detector test did not complete within 10s")
	}

	// After the race, the spec should still be valid JSON (we started
	// with `{"title":"test task"}`, JSON-injection branch should win
	// every iteration), and the final revision attempt should equal
	// `iterations`.
	rt.mu.RLock()
	finalSpec := rt.lease.TaskSpec
	rt.mu.RUnlock()
	var out map[string]any
	if err := json.Unmarshal(finalSpec, &out); err != nil {
		t.Fatalf("final spec is not valid JSON after concurrent updates: %v\nspec=%s", err, finalSpec)
	}
	rev, ok := out["revision"].(map[string]any)
	if !ok {
		t.Fatalf("expected revision block in final spec, got %s", finalSpec)
	}
	if attempt, ok := rev["attempt"].(float64); !ok || int(attempt) != iterations {
		t.Fatalf("expected final revision attempt=%d, got %#v", iterations, rev["attempt"])
	}
}
