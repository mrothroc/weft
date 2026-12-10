package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

type reportTestProvisioner struct {
	root    string
	cleaned bool
	err     error
}

func (p *reportTestProvisioner) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	if p.err != nil {
		return nil, p.err
	}
	return &Workspace{RootDir: p.root}, nil
}
func (p *reportTestProvisioner) Cleanup(context.Context, *Workspace) error {
	p.cleaned = true
	return nil
}

type reportTestSource struct {
	stubTaskSource
	calls   []string
	records int
}

func (s *reportTestSource) Complete(ctx context.Context, token string, result RunResult) error {
	s.calls = append(s.calls, "complete")
	return s.stubTaskSource.Complete(ctx, token, result)
}
func (s *reportTestSource) Fail(ctx context.Context, token, reason string) error {
	s.calls = append(s.calls, "fail")
	return s.stubTaskSource.Fail(ctx, token, reason)
}
func (s *reportTestSource) Escalate(ctx context.Context, token string, event EscalationEvent) error {
	s.calls = append(s.calls, "escalate")
	return s.stubTaskSource.Escalate(ctx, token, event)
}
func (s *reportTestSource) RecordGateEvaluation(context.Context, GateEvaluationRecord) error {
	s.records++
	return nil
}

func assertReportOutcome(t *testing.T, err error, kind string, cause error) {
	t.Helper()
	if cause != nil {
		var refusal *TerminalReportError
		if !errors.As(err, &refusal) || string(refusal.Report) != kind || !errors.Is(err, cause) {
			t.Errorf("refused %s must retain typed reporting cause; got %T: %v", kind, err, err)
		}
	} else if kind == "complete" {
		if err != nil {
			t.Errorf("accepted Complete: %v", err)
		}
	} else if !isHandledOutcome(err) {
		t.Errorf("accepted failure must return HandledRunError, got %T: %v", err, err)
	}
}

func TestTerminalRuntimeReports(t *testing.T) {
	for _, path := range []string{"complete", "ack", "provision", "engine", "credential", "timeout", "human", "budget", "unavailable", "gate_failure"} {
		t.Run(path, func(t *testing.T) {
			kinds := []string{"accepted", "fail", "escalate"}
			switch path {
			case "complete":
				kinds = []string{"accepted", "complete"}
			case "credential", "timeout", "gate_failure":
				kinds = []string{"accepted", "fail"}
			case "human", "unavailable":
				kinds = []string{"accepted", "escalate"}
			}
			for _, refused := range kinds {
				t.Run(refused, func(t *testing.T) {
					ctx := context.Background()
					source := &reportTestSource{}
					root := t.TempDir()
					prov := &reportTestProvisioner{root: root}
					engine := &stubEngine{output: gate.StageOutput{Data: "evidence"}}
					gates := &stubGateRunner{}
					lease := newTestLease()
					lease.Contract.RevisionBudget = 0
					cause := errors.New("report refused")
					switch refused {
					case "complete":
						source.completeErr = cause
					case "fail":
						source.failErr = cause
					case "escalate":
						source.escalateErr = cause
					}
					switch path {
					case "ack":
						source.ackErr = errors.New("ack failed")
					case "provision":
						prov.err = errors.New("provision failed")
					case "engine":
						engine.executeErr = errors.New("engine failed")
					case "timeout":
						// The contract cap must really fire on the attempt context;
						// an engine merely returning DeadlineExceeded is an engine
						// failure, not an execution timeout.
						lease.Contract.ExecutionTimeout = 10 * time.Millisecond
					case "budget", "human":
						gates.results = []gate.RunResult{{Accepted: false, Violations: []gate.Violation{{Description: "rejected"}}}}
					case "unavailable":
						gates.err = &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("unavailable")}
					case "gate_failure":
						gates.err = errors.New("invalid evidence")
					}
					var runEngine RuntimeEngine = engine
					if path == "timeout" {
						runEngine = &blockingEngine{}
					}
					rt := NewRunnerRuntime(lease, prov, runEngine, gates, source)
					if path == "human" {
						rt.SetEscalationClassifier(stubEscalationClassifier{})
					}
					if path == "credential" {
						secret := "report-test-secret-value"
						if err := os.WriteFile(filepath.Join(root, "evidence.txt"), []byte(secret), 0600); err != nil {
							t.Fatal(err)
						}
						rt.SetSecurityPolicy(&SecurityPolicy{Credentials: map[string]string{"TOKEN": secret}})
					}
					store := newMockCheckpointStore()
					rt.SetCheckpointStore(store)
					cp := BuildGateCheckpoint(GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, WorkspacePath: root, GateNames: lease.Contract.GateNames})
					if err := store.SaveCheckpoint(ctx, cp); err != nil {
						t.Fatal(err)
					}
					err := rt.Run(ctx)
					wantCalls := []string{"fail"}
					switch path {
					case "complete":
						wantCalls = []string{"complete"}
					case "timeout", "credential", "gate_failure":
						wantCalls = []string{"fail"}
					case "budget", "human", "unavailable":
						wantCalls = []string{"escalate"}
					}
					if refused == "fail" && len(wantCalls) == 2 {
						wantCalls = wantCalls[:1]
					}
					if !reflect.DeepEqual(source.calls, wantCalls) {
						t.Errorf("reports=%v want %v; no secondary report after refusal", source.calls, wantCalls)
					}
					if refused != "accepted" && refused == wantCalls[0] {
						assertReportOutcome(t, err, refused, cause)
						if prov.cleaned {
							t.Error("refused report destroyed workspace")
						}
						if store.deleteCount != 0 {
							t.Errorf("refused report deleted checkpoint: %d", store.deleteCount)
						}
						listed, listErr := store.ListCheckpoints(ctx)
						loaded, loadErr := store.LoadCheckpoint(ctx, lease.TaskID)
						if listErr != nil || loadErr != nil || len(listed) != 1 || loaded == nil {
							t.Errorf("operator List/Load cannot retrieve kept checkpoint: %v %v %v", listed, listErr, loadErr)
						} else {
							if !time.Now().Before(loaded.ExpiresAt) || loaded.ExpiresAt.Sub(loaded.CreatedAt) != 24*time.Hour {
								t.Errorf("unexpected retention: %+v", loaded)
							}
							if path != "complete" && path != "credential" && (!loaded.CreatedAt.Equal(cp.CreatedAt) || !loaded.ExpiresAt.Equal(cp.ExpiresAt)) {
								t.Error("refusal changed saved TTL")
							}
							if loaded.WorkspacePath != root {
								t.Error("lost workspace evidence")
							}
						}
					} else {
						if path == "timeout" {
							if !errors.Is(err, ErrExecutionTimeout) {
								t.Errorf("accepted timeout lost type: %v", err)
							}
						} else {
							kind := "fail"
							if path == "complete" {
								kind = "complete"
							}
							assertReportOutcome(t, err, kind, nil)
						}
						if store.deleteCount != 1 {
							t.Errorf("accepted final report must delete checkpoint once; got %d", store.deleteCount)
						}
					}
					if path == "unavailable" && source.records != 1 {
						t.Error("unavailable report requires durable audit first")
					}
				})
			}
		})
	}
}

func TestTerminalRuntimeDefaultEscalation(t *testing.T) {
	for _, refused := range []string{"accepted", "fail", "escalate"} {
		t.Run(refused, func(t *testing.T) {
			source := &reportTestSource{}
			cause := errors.New("refused")
			if refused == "fail" {
				source.failErr = cause
			}
			if refused == "escalate" {
				source.escalateErr = cause
			}
			rt := newRuntime(&stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, source)
			// Exercise this currently unselected helper branch without claiming dispatch reachability.
			err := rt.escalateForHumanReview(context.Background(), "OTHER", "", nil, nil)
			if refused == "escalate" {
				assertReportOutcome(t, err, refused, cause)
			} else {
				assertReportOutcome(t, err, "escalate", nil)
			}
			want := []string{"escalate"}

			if !reflect.DeepEqual(source.calls, want) {
				t.Errorf("reports=%v want %v", source.calls, want)
			}
			// Caller metadata never overrides the lease's engine/model;
			// the runtime's constructor records them from the lease.
			if source.lastEscalation != nil {
				if got := source.lastEscalation.Metadata["engine"]; got != rt.lease.RequiredEngine {
					t.Errorf("metadata engine = %q, want %q (metadata %v)", got, rt.lease.RequiredEngine, source.lastEscalation.Metadata)
				}
				if got := source.lastEscalation.Metadata["model"]; got != rt.lease.Contract.Model {
					t.Errorf("metadata model = %q, want %q (metadata %v)", got, rt.lease.Contract.Model, source.lastEscalation.Metadata)
				}
			}
		})
	}
}

// TestRunnerRuntimeEscalateMetadata_LeaseWins asserts the runtime funnel keeps the
// lease's engine/model even when a caller metadata map tries to set them. The
// worker funnel behaves the same way, so an escalated run is never
// misattributed to whatever a caller happened to pass.
func TestRunnerRuntimeEscalateMetadata_LeaseWins(t *testing.T) {
	source := &reportTestSource{}
	rt := newRuntime(&stubProvisioner{}, &stubEngine{}, &stubGateRunner{}, source)
	rt.lease.RequiredEngine = "codex"
	rt.lease.Contract.Model = "gpt-5"
	err := rt.escalateForHumanReview(context.Background(), "OTHER", "", nil, map[string]string{
		"engine": "caller-engine",
		"model":  "caller-model",
		"extra":  "kept",
	})
	if !isHandledOutcome(err) {
		t.Fatal(err)
	}
	if source.lastEscalation == nil {
		t.Fatal("no escalation recorded")
	}
	meta := source.lastEscalation.Metadata
	if got := meta["engine"]; got != "codex" {
		t.Errorf("metadata engine = %q, want %q (metadata %v)", got, "codex", meta)
	}
	if got := meta["model"]; got != "gpt-5" {
		t.Errorf("metadata model = %q, want %q (metadata %v)", got, "gpt-5", meta)
	}
	if got := meta["extra"]; got != "kept" {
		t.Errorf("caller metadata key extra = %q, want kept", got)
	}
}

func isHandledOutcome(err error) bool {
	var handled *HandledRunError
	return errors.As(err, &handled) && handled.Reason != ""
}

func TestActualTerminalLeaseLossRetainsRecoveryWrapper(t *testing.T) {
	cause := &LeaseLostError{Loss: LeaseLoss{TaskID: "task", ExecutionID: "execution", Reason: LeaseLossOwnerMismatch}}
	source := &reportTestSource{stubTaskSource: stubTaskSource{completeErr: cause}}
	prov := &reportTestProvisioner{root: t.TempDir()}
	rt := NewRunnerRuntime(newTestLease(), prov, &stubEngine{output: gate.StageOutput{Data: "evidence"}}, &stubGateRunner{}, source)
	err := rt.Run(context.Background())
	assertReportOutcome(t, err, "complete", cause)
	if !reflect.DeepEqual(source.calls, []string{"complete"}) {
		t.Fatalf("actual terminal loss submitted additional reports: %v", source.calls)
	}
	if prov.cleaned {
		t.Fatal("actual terminal loss destroyed recovery workspace")
	}
}
