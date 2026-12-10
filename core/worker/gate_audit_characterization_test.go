package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// The wrapper records attempted writes even when delivery is refused, while
// retaining the existing backend's acknowledged/uncertain commit behavior.
type characterizationAuditBackend struct {
	*auditRecoveryBackend
	attempted []executor.GateEvaluationRecord
	events    []string
}

func (b *characterizationAuditBackend) RecordGateEvaluation(ctx context.Context, record executor.GateEvaluationRecord) error {
	b.attempted = append(b.attempted, record)
	b.events = append(b.events, "audit")
	return b.auditRecoveryBackend.RecordGateEvaluation(ctx, record)
}
func (b *characterizationAuditBackend) Complete(ctx context.Context, token string, result executor.RunResult) error {
	b.events = append(b.events, "complete")
	return b.auditRecoveryBackend.Complete(ctx, token, result)
}
func (b *characterizationAuditBackend) Fail(ctx context.Context, token, reason string) error {
	b.events = append(b.events, "fail")
	return b.auditRecoveryBackend.Fail(ctx, token, reason)
}
func (b *characterizationAuditBackend) Escalate(ctx context.Context, token string, event executor.EscalationEvent) error {
	b.events = append(b.events, "escalate")
	return b.auditRecoveryBackend.Escalate(ctx, token, event)
}

func TestGateAuditCharacterizationBothRunners(t *testing.T) {
	for _, runner := range []string{"runtime", "workflow_work", "workflow_auto"} {
		outcomes := []string{"error", "unavailable"}
		if runner != "runtime" {
			outcomes = []string{"passed", "rejected", "error", "unavailable"}
		}
		for _, outcome := range outcomes {
			for _, delivery := range []string{"acknowledged", "missing", "refused", "uncertain", "wrapped_progress"} {
				t.Run(runner+"/"+outcome+"/"+delivery, func(t *testing.T) {
					t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
					b := &characterizationAuditBackend{auditRecoveryBackend: &auditRecoveryBackend{claim: "owner"}}
					if delivery == "refused" || delivery == "uncertain" {
						b.writeErr = errors.New("audit acknowledgment refused")
					}
					if delivery == "wrapped_progress" {
						b.writeErr = &executor.ProgressReportError{Err: errors.New("wrapped audit refusal")}
					}
					b.commitBeforeError = delivery == "uncertain"
					var reporter executor.TaskSource = b
					if delivery == "missing" {
						reporter = withoutAudit{TaskSource: b, WorkflowStateReporter: b}
					}
					var cause error
					switch outcome {
					case "error":
						cause = malformedAuditError()
					case "unavailable":
						cause = &gate.EvaluationError{Reason: "provider_unavailable", Err: errors.New("provider offline")}
					}
					w, lease, prov, cp, gates := auditLoop(t, runner == "workflow_auto", b.auditRecoveryBackend, reporter, outcome, cause)
					lease.Contract.GateNames = []string{"remote_check", "second_check"}
					prior := terminalCheckpoint(lease.TaskID, lease.LeaseToken, prov.rootDir)
					prior.ExpiresAt = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
					cp.checkpoints[lease.TaskID] = &prior
					before, err := json.Marshal(prior)
					if err != nil {
						t.Fatal(err)
					}
					artifact := filepath.Join(prov.rootDir, "audit-recovery-evidence")
					evidence := []byte("retain this workspace evidence\n")
					if err := os.WriteFile(artifact, evidence, 0600); err != nil {
						t.Fatal(err)
					}
					var runErr error
					if runner == "runtime" {
						engine := &wfMockEngine{}
						runtime := executor.NewRunnerRuntime(*lease, prov, engine, gates, reporter)
						runtime.SetCheckpointStore(cp)
						runErr = runtime.Run(context.Background())
						if engine.executeCalls != 1 {
							t.Errorf("engine calls = %d want 1", engine.executeCalls)
						}
					} else {
						runErr = w.runTask(context.Background(), lease)
					}
					wantCalls := 1
					if runner == "runtime" {
						wantCalls = 2
					}
					if len(gates.calls) != wantCalls {
						t.Errorf("gate names attempted = %v want count %d", gates.calls, wantCalls)
					}
					wantWrites := 1
					if delivery == "missing" {
						wantWrites = 0
					}
					if b.writes != wantWrites || len(b.attempted) != wantWrites {
						t.Fatalf("audit writes = %d attempted rows = %d want %d", b.writes, len(b.attempted), wantWrites)
					}
					if wantWrites == 1 {
						assertCharacterizationAuditRecord(t, b.attempted[0], runner, outcome, cause)
					}
					if delivery != "acknowledged" {
						var recovery *executor.GateEvaluationRecoveryError
						if !errors.As(runErr, &recovery) {
							t.Fatalf("want GateEvaluationRecoveryError, got %T: %v", runErr, runErr)
						}
						if delivery != "missing" && !errors.Is(runErr, b.writeErr) {
							t.Errorf("lost recorder cause: %v", runErr)
						}
						if outcome == "error" || runner == "runtime" {
							if !errors.Is(runErr, cause) {
								t.Errorf("lost existing evaluator cause: %v", runErr)
							}
						}
						if len(b.completeCalls)+len(b.failCalls)+len(b.escalateCalls) != 0 || prov.cleanedUp != 0 {
							t.Errorf("continued after unacknowledged audit: events=%v cleanup=%d", b.events, prov.cleanedUp)
						}
						after, err := json.Marshal(cp.get(lease.TaskID))
						if err != nil {
							t.Fatal(err)
						}
						if cp.saveCount != 0 || cp.deleteCount != 0 || string(after) != string(before) {
							t.Errorf("checkpoint changed: saves=%d deletes=%d before=%s after=%s", cp.saveCount, cp.deleteCount, before, after)
						}
						if b.state != b.atGateState || b.entries != b.atGateEntries || b.claim != "owner" {
							t.Errorf("advanced after audit refusal: state=%q/%q entries=%d/%d claim=%q", b.state, b.atGateState, b.entries, b.atGateEntries, b.claim)
						}
						got, err := os.ReadFile(artifact)
						if err != nil || !reflect.DeepEqual(got, evidence) {
							t.Errorf("recovery evidence changed: bytes=%q err=%v", got, err)
						}
						wantRecords := 0
						if delivery == "uncertain" {
							wantRecords = 1
						}
						if len(b.records) != wantRecords {
							t.Errorf("durable rows = %d want %d", len(b.records), wantRecords)
						}
						return
					}
					var recovery *executor.GateEvaluationRecoveryError
					if errors.As(runErr, &recovery) {
						t.Fatalf("acknowledged audit returned recovery: %v", runErr)
					}
					if outcome == "passed" {
						if runErr != nil {
							t.Fatal(runErr)
						}
					} else {
						var handled *executor.HandledRunError
						if !errors.As(runErr, &handled) {
							t.Fatalf("want handled outcome after acknowledgment, got %v", runErr)
						}
					}
					terminal := "fail"
					if outcome == "passed" {
						terminal = "complete"
					}
					if outcome == "unavailable" || (outcome == "rejected" && runner == "workflow_work") {
						terminal = "escalate"
					}
					// This auto-edge fixture has no direct preceding work state.
					// Its acknowledged rejection currently produces a handled Fail.
					if outcome == "rejected" && runner == "workflow_auto" && !strings.Contains(runErr.Error(), "no previous work state found") {
						t.Errorf("auto rejection disposition changed: %v", runErr)
					}
					if !reflect.DeepEqual(b.events, []string{"audit", terminal}) || len(b.records) != 1 {
						t.Errorf("audit acknowledgment must precede disposition: events=%v rows=%d", b.events, len(b.records))
					}
				})
			}
		}
	}
}

func assertCharacterizationAuditRecord(t *testing.T, record executor.GateEvaluationRecord, runner, outcome string, cause error) {
	t.Helper()
	if _, err := uuid.Parse(record.EvaluationID); err != nil {
		t.Errorf("invalid evaluation identity %q: %v", record.EvaluationID, err)
	}
	if record.SchemaVersion != 1 || record.TaskID != "audit-task" || record.Engine != "engine" || record.Model != "model" || record.Attempt != 1 {
		t.Errorf("audit identity = %+v", record)
	}
	from, to, name := "working", "checked", "remote_check"
	if runner == "workflow_auto" {
		from, to = "inspect", "done"
	}
	if runner == "runtime" {
		from, to, name = "gate", "accept", "remote_check,second_check"
	}
	if record.FromState != from || record.ToState != to || record.GateName != name {
		t.Errorf("audit attribution = %s->%s/%s want %s->%s/%s", record.FromState, record.ToState, record.GateName, from, to, name)
	}
	if record.Outcome != outcome || record.Passed != (outcome == "passed") || len(record.Violations) != 0 {
		t.Errorf("audit outcome = %+v", record)
	}
	policy := "none"
	if outcome == "unavailable" {
		policy = "escalate"
	}
	if record.PolicyAction != policy {
		t.Errorf("policy action = %q want %q", record.PolicyAction, policy)
	}
	if cause != nil {
		if record.Diagnostic != cause.Error() {
			t.Errorf("diagnostic = %q want %q", record.Diagnostic, cause.Error())
		}
	} else if record.Diagnostic != "" {
		t.Errorf("verdict diagnostic = %q want empty", record.Diagnostic)
	}
	if outcome == "unavailable" {
		if record.UnavailableReason != "provider_unavailable" || record.UnavailabilityClass != gate.UnavailabilityUnavailable || record.ErrorClass != "" {
			t.Errorf("unavailable classification = %+v", record)
		}
	} else if record.UnavailableReason != "" || record.UnavailabilityClass != "" {
		t.Errorf("non-unavailable row has unavailable classification: %+v", record)
	}
	if outcome == "error" {
		if record.ErrorClass != "malformed_evidence" {
			t.Errorf("error class = %q want malformed_evidence", record.ErrorClass)
		}
	} else if record.ErrorClass != "" {
		t.Errorf("non-error row has error class %q", record.ErrorClass)
	}
}
