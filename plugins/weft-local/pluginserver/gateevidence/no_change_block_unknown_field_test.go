//go:build unix

package gateevidence_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/evidencefixture"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

type noChangeAttempt struct {
	artifact string
	change   bool
}

type noChangeAttemptEngine struct {
	t        *testing.T
	base     string
	attempts []noChangeAttempt

	mu    sync.Mutex
	calls int
	specs []string
}

func (e *noChangeAttemptEngine) Execute(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.mu.Lock()
	idx := e.calls
	e.calls++
	e.specs = append(e.specs, string(lease.TaskSpec))
	e.mu.Unlock()
	if idx >= len(e.attempts) {
		return gate.StageOutput{}, fmt.Errorf("unexpected engine attempt %d", idx+1)
	}
	if ws.ManagedIdentity == nil || ws.ManagedIdentity.BaseCommit != e.base {
		return gate.StageOutput{}, fmt.Errorf("fixture was not allocated from its pinned managed base")
	}
	if idx == 0 {
		if got := runEvidenceGit(e.t, ws.RootDir, "rev-parse", "HEAD"); got != e.base {
			return gate.StageOutput{}, fmt.Errorf("fixture start head %s differs from base %s", got, e.base)
		}
	}
	attempt := e.attempts[idx]
	if attempt.change {
		runEvidenceWrite(e.t, ws.RootDir, "result/answer.txt", fmt.Sprintf("changed on attempt %d\n", idx+1))
		runEvidenceCommit(e.t, ws.RootDir, fmt.Sprintf("attempt %d result", idx+1))
	}
	return gate.StageOutput{Stage: "execute", Data: attempt.artifact}, nil
}

func runNoChangeBlockManaged(t *testing.T, budget int, attempts []noChangeAttempt) (string, *runEvidenceReporter, *runEvidenceProtocolRunner, *noChangeAttemptEngine, error) {
	t.Helper()
	source := runEvidenceSource(t)
	runEvidenceInitializeGit(t, source, true)
	base := runEvidenceGit(t, source, "rev-parse", "HEAD")
	ref := executor.LeaseRef{Token: fmt.Sprintf("no-change-unknown-field-%d", budget), Generation: "1"}
	baseDir := t.TempDir()
	if err := os.Chmod(baseDir, 0700); err != nil {
		t.Fatal(err)
	}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		BaseDir: baseDir, SourceRoot: source,
		Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Minute, ServerTime: time.Now().UTC()},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := &noChangeAttemptEngine{t: t, base: base, attempts: attempts}
	protocol := &runEvidenceProtocolRunner{handler: gateEvaluateHandler(t, source)}
	lease := &executor.TaskLease{
		Run:    executor.RunBinding{RunID: "no-change-unknown-field-run", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: ref},
		TaskID: "no-change-unknown-field-task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, RequiredEngine: "fixture",
		TaskSpec: json.RawMessage(`{"task":{"title":"Update the answer","acceptance_criteria":"Update result/answer.txt."}}`),
		Contract: executor.TaskContract{RepoURL: source, RevisionBudget: budget},
		Workflow: &executor.WorkflowSpec{ProcessYAML: `process: {name: no-change-block-fixture}
initial: work
states:
 - {name: work, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work, to: [done]}
gates: {acceptance_check: {}}
gate_bindings:
 - {transition: {from: work, to: done}, gate: acceptance_check, auto: true}
`},
	}
	reporter := &runEvidenceReporter{}
	runner := coreworker.NewWorkflowRunner(reporter, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provider, protocol)
	runner.SetPromptContextExtractor(workflow.NewPromptContextExtractor())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	runErr := runner.RunWorkflow(withEvidenceFixtureGrant(ctx, lease), lease)
	return source, reporter, protocol, engine, runErr
}

func noChangeResultBranch(t *testing.T, source string) string {
	t.Helper()
	refs := strings.Fields(runEvidenceGit(t, source, "for-each-ref", "--format=%(refname)", "refs/heads/weft/lease/"))
	if len(refs) != 1 {
		t.Fatalf("result branches = %v, want exactly one retained lease branch", refs)
	}
	return refs[0]
}

func assertCommittedResultOnBranch(t *testing.T, source string, want string) {
	t.Helper()
	branch := noChangeResultBranch(t, source)
	if got := runEvidenceGit(t, source, "show", branch+":result/answer.txt"); got != want {
		t.Fatalf("result branch %s content = %q, want %q", branch, got, want)
	}
}

func assertMalformedCorrectableRejection(t *testing.T, results []gate.GateResult, index int) {
	t.Helper()
	if index >= len(results) {
		t.Fatalf("missing gate result %d in %+v", index, results)
	}
	result := results[index]
	if result.Passed {
		t.Fatalf("gate result %d unexpectedly passed: %+v", index, result)
	}
	found := false
	for _, violation := range result.Violations {
		if violation.Type == "completion_evidence" && violation.Severity == "HIGH" && strings.Contains(violation.Description, "malformed no-change block") {
			found = true
		}
	}
	if !found {
		t.Fatalf("gate result %d lacked malformed completion_evidence finding: %+v", index, result)
	}
}

// TestNoChangeBlockUnknownFieldDoesNotFailCompletedWork proves that a malformed
// optional no-change block beside an already committed tree is a correctable
// gate finding. A revision-budget credit returns the finding to the same engine
// (no separate rewrite counter), and exhaustion ends in the ordinary
// budget-exhaustion outcome with the committed work retained on its result branch.
//
// Mutation proof: moving ParseArtifact back before the tree comparison, or
// dropping the changed-tree malformed branch in Evaluate, makes both budget
// cases fail on the protocol error / missing malformed completion finding.
func TestNoChangeBlockUnknownFieldDoesNotFailCompletedWork(t *testing.T) {
	runEvidenceEnvironment(t)
	malformed := []struct {
		name, payload string
	}{
		{"unknown_field", strings.TrimSuffix(evidencefixture.ValidRunEvidencePayload, "}") + `,"extra":"ignore"}`},
		{"placeholder_name", strings.Replace(evidencefixture.ValidRunEvidencePayload, "Inspect answer.txt", "placeholder", 1)},
	}
	for _, tc := range malformed {
		t.Run(tc.name+"/revises_within_existing_budget", func(t *testing.T) {
			source, reporter, protocol, engine, runErr := runNoChangeBlockManaged(t, 1, []noChangeAttempt{
				{artifact: runEvidenceBlock(tc.payload), change: true},
				{artifact: "Committed the requested result locally.", change: false},
			})
			if runErr != nil {
				t.Fatalf("malformed optional block failed completed work: %v", runErr)
			}
			if engine.calls != 2 || protocol.calls != 2 || len(protocol.results) != 2 {
				t.Fatalf("attempts engine=%d gate=%d results=%d, want two each", engine.calls, protocol.calls, len(protocol.results))
			}
			if reporter.complete != 1 || reporter.fail != 0 || reporter.escalate != 0 {
				t.Fatalf("outcomes complete=%d fail=%d escalate=%d, want one completion", reporter.complete, reporter.fail, reporter.escalate)
			}
			assertMalformedCorrectableRejection(t, protocol.results, 0)
			if !protocol.results[1].Passed {
				t.Fatalf("corrected attempt did not pass: %+v", protocol.results[1])
			}
			if reporter.last.RevisionCount != 1 {
				t.Fatalf("revision count = %d, want one existing budget credit", reporter.last.RevisionCount)
			}
			findingReturned := false
			if len(engine.specs) == 2 {
				findingReturned = strings.Contains(engine.specs[1], "completion_evidence") &&
					strings.Contains(engine.specs[1], "malformed no-change block")
			}
			if !findingReturned {
				t.Fatalf("revised engine attempt did not receive the malformed-block finding: %v", engine.specs)
			}
			assertCommittedResultOnBranch(t, source, "changed on attempt 1")
		})
		t.Run(tc.name+"/budget_exhaustion_keeps_result_branch", func(t *testing.T) {
			source, reporter, protocol, engine, runErr := runNoChangeBlockManaged(t, 0, []noChangeAttempt{
				{artifact: runEvidenceBlock(tc.payload), change: true},
			})
			var handled *executor.HandledRunError
			if !errors.As(runErr, &handled) {
				t.Fatalf("budget exhaustion error = %v, want handled escalation", runErr)
			}
			if engine.calls != 1 || protocol.calls != 1 || len(protocol.results) != 1 {
				t.Fatalf("attempts engine=%d gate=%d results=%d, want one each", engine.calls, protocol.calls, len(protocol.results))
			}
			if reporter.complete != 0 || reporter.fail != 0 || reporter.escalate != 1 || len(reporter.escalations) != 1 {
				t.Fatalf("outcomes complete=%d fail=%d escalate=%d events=%d, want one escalation", reporter.complete, reporter.fail, reporter.escalate, len(reporter.escalations))
			}
			if event := reporter.escalations[0]; event.Reason != executor.EscalationReasonBudgetExhausted || event.RevisionBudget != 0 || event.RevisionCount != 0 {
				t.Fatalf("escalation = %+v, want zero-budget exhaustion after no rerun", event)
			}
			assertMalformedCorrectableRejection(t, protocol.results, 0)
			assertCommittedResultOnBranch(t, source, "changed on attempt 1")
		})
	}
}
