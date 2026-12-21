package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type roundReviewFixture struct {
	artifactHookFixture
	rounds                     int
	identical, approve, legacy bool
}

func (h *roundReviewFixture) Invoke(ctx context.Context, request executor.ArtifactRequest) (executor.ArtifactAck, error) {
	ack, err := h.artifactHookFixture.Invoke(ctx, request)
	if err != nil || request.Phase != "publish" || request.Binding.Stage != "inspect" {
		return ack, err
	}
	h.rounds++
	ack.Revision = "revision-" + strconv.Itoa(h.rounds)
	if h.approve && h.rounds == 3 {
		ack.Review = "approved"
		return ack, nil
	}
	anchor := ack.Revision
	if h.identical {
		anchor = "stable"
	}
	ack.Review, ack.NextState = "revision_required", "compose"
	if h.legacy {
		ack.Feedback = []string{fmt.Sprintf("open finding %d", h.rounds)}
		return ack, nil
	}
	ack.Findings = []executor.ArtifactFinding{{Category: "correctness", Severity: "HIGH", TargetAnchor: anchor, Message: fmt.Sprintf("open finding %d", h.rounds)}}
	return ack, nil
}

func TestRevisionRoundsRepeated(t *testing.T) {
	checkRevisionRounds(t, 5, 2, true, false, false)
}

func TestRevisionRoundsChanging(t *testing.T) {
	checkRevisionRounds(t, 3, 3, false, false, false)
}

func TestRevisionRoundsLegacy(t *testing.T) {
	checkRevisionRounds(t, 3, 3, false, false, true)
}

func TestRevisionRoundsConverge(t *testing.T) {
	checkRevisionRounds(t, 3, 3, false, true, false)
}

func checkRevisionRounds(t *testing.T, maxRounds, wantRounds int, identical, approve, legacy bool) {
	t.Helper()
	if !executor.ArtifactPlatformSupported {
		t.Skip("collector support is limited to Linux and Darwin")
	}
	for _, placement := range []string{"adhoc", "pool"} {
		t.Run(placement, func(t *testing.T) {
			raw := fmt.Sprintf(`process: {name: opaque}
initial: compose
states:
 - name: compose
   executor_action: compose
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - name: inspect
   executor_action: inspect
   execution: {max_revision_rounds: %d}
   outputs: [{name: opaque, path: .weft/artifacts/output.md}]
   artifact_hook: {version: 1, handler: opaque}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: compose, to: [inspect]}
 - {from: inspect, to: [done, compose]}
`, maxRounds)
			run := executor.RunBinding{RunID: "round-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: placement, Lease: executor.LeaseRef{Token: "token", Generation: "1"}}
			lease := &executor.TaskLease{Run: run, TaskSpec: json.RawMessage(`{"task":{"title":"fixture"}}`), TaskID: "task", ExecutionID: "fixture", LeaseToken: "token", LeaseGeneration: "1", RequiredEngine: "fixture", Contract: executor.TaskContract{RevisionBudget: 10, ExecutionSettingsVersion: 1, ExecutorDefaults: executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "fixture"}}}, Workflow: &executor.WorkflowSpec{ProcessYAML: raw}}
			state := &artifactRunState{c: executor.RunStateContext{Run: run, ExecutionID: "fixture", AuthorRef: "fixture", Subject: executor.RunStateSubject{TaskRef: "task"}, Workflow: executor.RunStateWorkflow{SHA256: "sha"}}}
			hooks := &roundReviewFixture{identical: identical, approve: approve, legacy: legacy}
			backend := &wfMockBackend{}
			provisioner := &wfMockProvisioner{rootDir: t.TempDir()}
			returned := false
			writer := &artifactRunEngine{write: true, returned: &returned}
			calls := 0
			engine := processObservationEngineFunc(func(ctx context.Context, l executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
				calls++
				if calls > 2*wantRounds {
					return gate.StageOutput{}, fmt.Errorf("unwanted extra engine launch %d", calls)
				}
				return writer.Execute(ctx, l, ws)
			})
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provisioner, nil)
			runner.runStates, runner.artifactHooks, runner.executionSettingsVersion = state, hooks, 1
			err := runner.RunWorkflow(executor.WithDiagnosticSanitizer(t.Context(), func(v string) string { return v }), lease)
			if calls != 2*wantRounds || hooks.rounds != wantRounds {
				t.Fatalf("launches=%d rounds=%d, want %d and %d: %v", calls, hooks.rounds, 2*wantRounds, wantRounds, err)
			}
			for _, visit := range state.s.StageVisits {
				if visit.Status != "complete" {
					t.Fatalf("visit left open: %+v", visit)
				}
			}
			if approve {
				if err != nil || len(backend.completeCalls) != 1 || len(backend.escalateCalls) != 0 {
					t.Fatalf("approval failed: %v backend=%+v", err, backend)
				}
				return
			}
			if err == nil || len(backend.escalateCalls) != 1 || len(backend.failCalls) != 0 || len(backend.completeCalls) != 0 || provisioner.cleanedUp != 0 {
				t.Fatalf("expected one retained escalation: %v backend=%+v", err, backend)
			}
			event := backend.escalateCalls[0].event
			for _, want := range []string{"opaque-ref", fmt.Sprintf("revision-%d", wantRounds), fmt.Sprintf("open finding %d", wantRounds), fmt.Sprintf("round %d", wantRounds)} {
				if !strings.Contains(event.Question, want) {
					t.Fatalf("question missing %q: %q", want, event.Question)
				}
			}
			if event.RevisionCount != wantRounds-1 || event.Metadata["round_count"] != strconv.Itoa(wantRounds) {
				t.Fatalf("round and credit counts: %+v", event)
			}
		})
	}
}

func TestRevisionRoundsFindingIdentity(t *testing.T) {
	finding := executor.ArtifactFinding{RuleID: "R1", Category: "fallback", Severity: "HIGH", TargetAnchor: "AC6", Message: "first at 12:00"}
	other := executor.ArtifactFinding{Category: "boundary", Severity: "LOW", TargetAnchor: "section-2"}
	for _, tc := range []struct {
		name   string
		change func(*executor.ArtifactFinding)
		equal  bool
	}{
		{"trim-anchor", func(f *executor.ArtifactFinding) { f.TargetAnchor = "\t AC6 \n" }, true},
		{"anchor-case", func(f *executor.ArtifactFinding) { f.TargetAnchor = "ac6" }, false},
		{"anchor-change", func(f *executor.ArtifactFinding) { f.TargetAnchor = "AC7" }, false},
		{"rule-change", func(f *executor.ArtifactFinding) { f.RuleID = "R2" }, false},
		{"severity-change", func(f *executor.ArtifactFinding) { f.Severity = "MEDIUM" }, false},
		{"missing-anchor", func(f *executor.ArtifactFinding) { f.TargetAnchor = " " }, false},
		{"opaque-text-and-token-case", func(f *executor.ArtifactFinding) {
			f.RuleID, f.Severity, f.Message, f.Recommendation = " r1 ", " high ", "rewritten at 12:01", "different advice"
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changed := finding
			tc.change(&changed)
			if got := sameArtifactFindings([]executor.ArtifactFinding{finding, other}, []executor.ArtifactFinding{other, changed, changed}); got != tc.equal {
				t.Fatalf("match=%t want %t", got, tc.equal)
			}
		})
	}
	changed := other
	changed.Category = "different"
	if sameArtifactFindings([]executor.ArtifactFinding{other}, []executor.ArtifactFinding{changed}) ||
		sameArtifactFindings([]executor.ArtifactFinding{finding, other}, []executor.ArtifactFinding{finding}) ||
		sameArtifactFindings(nil, nil) ||
		sameArtifactFindings([]executor.ArtifactFinding{{Message: "opaque"}}, []executor.ArtifactFinding{{Message: "opaque"}}) {
		t.Fatal("different or unidentified sets matched")
	}
}

func TestRevisionRoundsQuestion(t *testing.T) {
	meta := map[string]string{}
	finding := executor.ArtifactFinding{Severity: "HIGH", Message: strings.Repeat("é", 412)}
	data := executor.ArtifactStageOutput{
		Inputs:  []executor.ArtifactInput{{StoredRef: "actual-input", Revision: "reviewed-revision"}},
		Receipt: executor.ArtifactAck{StoredRef: "ref", Revision: "later-revision", Findings: []executor.ArtifactFinding{finding}},
	}
	question := artifactRoundQuestion(executor.WithDiagnosticSanitizer(t.Context(), func(v string) string { return v }), data, 5, 5, "STAGE_REVISION_ROUND_LIMIT", meta)
	if !utf8.ValidString(question) || len(question) > 512 || !strings.Contains(question, "actual-input@reviewed-revision") ||
		!strings.Contains(question, "round 5/5") || !strings.Contains(question, "metadata") {
		t.Fatalf("question lacks usable evidence: %q", question)
	}
	var got []executor.ArtifactFinding
	if err := json.Unmarshal([]byte(meta["artifact_findings"]), &got); err != nil || len(got) != 1 || got[0] != finding {
		t.Fatalf("large finding was lost: %+v %v", got, err)
	}
}

func TestRevisionRoundsSkipOnlyBoundRefusal(t *testing.T) {
	binding := executor.ArtifactBinding{RunID: "run", Stage: "inspect", Actor: "reviewer", Visit: 1, TaskRef: "task", WorkflowDigest: "workflow", Attempt: 1, Generation: "gen"}
	ack := executor.ArtifactAck{Binding: binding, Phase: "publish", Review: "revision_required", Receipt: "receipt", LifecycleAcknowledged: true, LifecycleSatisfied: true, Findings: []executor.ArtifactFinding{{RuleID: "rule", Severity: "HIGH", TargetAnchor: "section"}}}
	visit := func(n uint64, data any) executor.RunStateVisit {
		b, err := json.Marshal(struct{ Data any }{data})
		if err != nil {
			t.Fatal(err)
		}
		return executor.RunStateVisit{Number: n, Stage: "inspect", ActorRef: "reviewer", IndependentOf: "source", Status: "complete", Attempt: 1, Generation: "gen", Output: executor.RunStateArtifact{Content: string(b)}}
	}
	first := visit(1, executor.ArtifactStageOutput{Receipt: ack})
	ack.Binding.Visit = 3
	last := visit(3, executor.ArtifactStageOutput{Receipt: ack})
	binding.Visit = 2
	for _, tc := range []struct {
		name   string
		number uint64
	}{{"valid", 2}, {"other-visit", 1}, {"missing", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			binding.Visit = tc.number
			marker := map[string]any{}
			if tc.number != 0 {
				marker["artifact_refusal"] = map[string]any{"binding": binding, "operation_key": executor.ArtifactDigest("operation"), "input_digest": executor.ArtifactDigest("input"), "reason": "ARTIFACT_VERDICT_INVALID"}
			}
			record := executor.RunState{StageVisits: []executor.RunStateVisit{first, visit(2, marker), last}}
			rounds, repeated, err := artifactRevisionRounds(record, "inspect", ack)
			if tc.number == 2 {
				if err != nil || rounds != 2 || !repeated {
					t.Fatalf("expected two repeated rounds, got %d %v %v", rounds, repeated, err)
				}
			} else if err == nil {
				t.Fatal("skipped missing or unbound receipt")
			}
		})
	}
}
