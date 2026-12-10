package worker

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func checkpointCounts(t *testing.T) map[string]int64 {
	t.Helper()
	b, err := json.Marshal(executor.GlobalCheckpointMetrics.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]int64{}
	if err = json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}
func assertDeleteDeltas(t *testing.T, before map[string]int64, ordinary, expired, corrupt int64) {
	t.Helper()
	after := checkpointCounts(t)
	for key, want := range map[string]int64{"checkpoint_delete_total": ordinary, "checkpoint_prune_expired_total": expired, "checkpoint_prune_corrupt_total": corrupt} {
		if got := after[key] - before[key]; got != want {
			t.Errorf("%s delta=%d want %d", key, got, want)
		}
	}
}

func TestTerminalResumeReports(t *testing.T) {
	for _, path := range []string{"all_passed", "remaining", "rejected", "workspace_missing", "resume_failed"} {
		t.Run(path, func(t *testing.T) {
			for _, refused := range []bool{false, true} {
				name := "accepted"
				if refused {
					name = "refused"
				}
				t.Run(name, func(t *testing.T) {
					ctx := context.Background()
					logs := terminalLogs(t)
					store := newResumeMockCheckpointStore()
					cp := terminalCheckpoint("task-a", "token-a", t.TempDir())
					kind := "escalate"
					cause := errors.New("resume report refused")
					if path == "all_passed" {
						cp.PassedGates = []gate.GateResult{{GateName: "inspect", Passed: true}}
					}
					if path == "all_passed" || path == "remaining" {
						kind = "complete"
					}
					if path == "workspace_missing" {
						cp.WorkspacePath += "/missing"
					}
					store.add(cp)
					backend := &reportBackend{report: func(k, token string) error {
						if store.count() != 1 {
							t.Error("checkpoint removed before report accepted")
						}
						if k != kind {
							t.Errorf("unexpected secondary report %s (want %s)", k, kind)
						}
						if refused {
							return cause
						}
						return nil
					}}
					gr := &wfMockGateRunner{fn: func(_ context.Context, n []string, _ gate.StageOutput) (*gate.RunResult, error) {
						if path == "rejected" {
							return rejectResult(n[0], "rejected"), nil
						}
						if path == "resume_failed" {
							return nil, errors.New("gate failed")
						}
						return approveResult(n[0]), nil
					}}
					w := newTestWorkerLoop(nil, backend, nil, nil, nil, gr, WorkerIdentity{}, 1, 0, 0)
					w.SetCheckpointStore(store)
					w.leaser.(*fixtureRenewalLeaser).resolver = store
					before := checkpointCounts(t)
					err := w.processCheckpoint(ctx, &cp)
					if refused {
						assertTerminalError(t, err, kind, cause)
						assertKept(t, store, cp.TaskID)
						assertDeleteDeltas(t, before, 0, 0, 0)
						if strings.Contains(logs.text(), "checkpoint resume succeeded") {
							t.Error("refused resume claimed success")
						}
						if checkpointCounts(t)["resume_success_total"] != before["resume_success_total"] {
							t.Error("refused report incremented ResumeOK")
						}
						kept, _ := store.LoadCheckpoint(ctx, cp.TaskID)
						if kept != nil && (!kept.ExpiresAt.Equal(cp.ExpiresAt) || !kept.CreatedAt.Equal(cp.CreatedAt)) {
							t.Error("resume refreshed TTL")
						}
					} else {
						if kind == "complete" {
							if err != nil {
								t.Error(err)
							}
						} else {
							assertHandled(t, err)
							if strings.Contains(logs.text(), "checkpoint resume succeeded") {
								t.Error("handled escalation logged completion")
							}
						}
						assertDeleteDeltas(t, before, 1, 0, 0)
						if store.count() != 0 {
							t.Error("accepted resume retained checkpoint")
						}
					}
					if len(backend.failCalls) != 0 {
						t.Error("secondary Fail")
					}
					wantEsc := 0
					if kind == "escalate" {
						wantEsc = 1
					}
					if len(backend.escalateCalls) != wantEsc {
						t.Errorf("Escalate calls=%d want=%d; resume refusal cascaded", len(backend.escalateCalls), wantEsc)
					}
				})
			}
		})
	}
}

type pruningStore struct {
	*resumeMockCheckpointStore
	deleteErr error
}

func (s *pruningStore) DeleteCheckpoint(ctx context.Context, id string) error {
	if s.deleteErr != nil {
		return s.deleteErr
	}
	return s.resumeMockCheckpointStore.DeleteCheckpoint(ctx, id)
}
func TestTerminalCheckpointPruning(t *testing.T) {
	for _, path := range []string{"expired", "corrupt", "no_token", "expired_corrupt", "unaddressable"} {
		t.Run(path, func(t *testing.T) {
			for _, mode := range []string{"accepted", "refused", "delete_failed"} {
				t.Run(mode, func(t *testing.T) {
					ctx := context.Background()
					store := &pruningStore{resumeMockCheckpointStore: newResumeMockCheckpointStore()}
					cp := terminalCheckpoint("task-a", "token-a", t.TempDir())
					cause := errors.New("refused pruning escalation")
					switch path {
					case "expired":
						cp.ExpiresAt = time.Now().Add(-time.Second)
					case "corrupt":
						cp.GateNames = nil
					case "no_token":
						cp.LeaseToken = ""
					case "expired_corrupt":
						cp.ExpiresAt = time.Now().Add(-time.Second)
						cp.GateNames = nil
					case "unaddressable":
						cp.TaskID = ""
					}
					store.add(cp)
					if mode == "delete_failed" {
						store.deleteErr = errors.New("store offline")
					}
					backend := &reportBackend{report: func(kind, token string) error {
						if mode == "refused" {
							return cause
						}
						return nil
					}}
					w := newTestWorkerLoop(nil, backend, nil, nil, nil, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, 0, 0)
					w.SetCheckpointStore(store)
					w.leaser.(*fixtureRenewalLeaser).resolver = store
					before := checkpointCounts(t)
					err := w.processCheckpoint(ctx, &cp)
					// Only a bound acquisition may report or delete, and a
					// prune deletes only after its escalation is accepted.
					bindable := cp.LeaseToken != "" && cp.TaskID != ""
					var admission *RunAdmissionError
					if !bindable && !errors.As(err, &admission) {
						t.Errorf("unbindable checkpoint = %v, want run admission refusal", err)
					}
					if bindable && mode == "refused" {
						assertTerminalError(t, err, "escalate", cause)
					}
					removed := bindable && mode == "accepted"
					expired, corrupt := int64(0), int64(0)
					if removed {
						if path == "expired" {
							expired = 1
						} else {
							corrupt = 1
						}
					}
					assertDeleteDeltas(t, before, 0, expired, corrupt)
					rows, _ := store.ListCheckpoints(ctx)
					_, loadErr := store.LoadCheckpoint(ctx, cp.TaskID)
					if removed && (len(rows) != 0 || loadErr == nil) {
						t.Error("unusable checkpoint was not pruned")
					}
					if !removed && len(rows) != 1 {
						t.Error("retained record lost")
					}
					if !bindable && len(backend.escalateCalls) != 0 {
						t.Error("reported without a bound acquisition")
					}
					priorReports := len(backend.escalateCalls)
					if removed {
						if err := w.resumePendingCheckpoints(ctx); err != nil {
							t.Fatal(err)
						}
						if len(backend.escalateCalls) != priorReports {
							t.Error("next startup re-escalated pruned record")
						}
					}
				})
			}
		})
	}
}

func TestTerminalWorkerDispatch(t *testing.T) {
	for _, path := range []string{"complete", "escalate", "audit", "workflow_fallback", "factory_fallback", "runtime"} {
		t.Run(path, func(t *testing.T) {
			for _, refused := range []bool{false, true} {
				name := "accepted"
				if refused {
					name = "refused"
				}
				t.Run(name, func(t *testing.T) {
					ctx := context.Background()
					logs := terminalLogs(t)
					store := newResumeMockCheckpointStore()
					prov := &wfMockProvisioner{rootDir: t.TempDir()}
					lease := terminalLease()
					store.add(terminalCheckpoint(lease.TaskID, lease.LeaseToken, prov.rootDir))
					cause := errors.New("worker report refused")
					backend := &reportBackend{report: func(string, string) error {
						if refused {
							return cause
						}
						return nil
					}}
					engine := &wfMockEngine{}
					factory := func(string) (executor.RuntimeEngine, error) {
						if path == "factory_fallback" {
							return nil, errors.New("engine unavailable")
						}
						return engine, nil
					}
					if path == "workflow_fallback" {
						lease.Workflow.ProcessYAML = "invalid"
					}
					if path == "factory_fallback" || path == "runtime" {
						lease.Workflow = nil
					}
					var gr executor.GateRunnerIface = workerAcceptingGateRunner{}
					if path == "escalate" || path == "audit" {
						gr = &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
							return nil, &gate.EvaluationError{Reason: "transport_failure"}
						}}
					}
					var reporter executor.TaskSource = backend
					if path == "audit" {
						reporter = withoutAudit{TaskSource: &backend.wfMockBackend, WorkflowStateReporter: &backend.wfMockBackend}
					}
					w := newTestWorkerLoop(nil, reporter, nil, factory, prov, gr, WorkerIdentity{}, 1, 0, 0)
					w.SetCheckpointStore(store)
					w.leaser.(*fixtureRenewalLeaser).resolver = store
					err := w.runTask(ctx, lease)
					wantFail := 0
					kind := "complete"
					if path == "workflow_fallback" || path == "factory_fallback" {
						wantFail = 1
						kind = "fail"
					}
					if path == "escalate" {
						kind = "escalate"
					}
					if path == "audit" {
						var recovery *executor.GateEvaluationRecoveryError
						if !errors.As(err, &recovery) {
							t.Errorf("audit recovery hidden: %v", err)
						}
						assertKept(t, store, lease.TaskID)
					} else if refused {
						assertTerminalError(t, err, kind, cause)
						assertKept(t, store, lease.TaskID)
						if strings.Contains(logs.text(), "workflow completed") || strings.Contains(logs.text(), "task completed") {
							t.Error("refusal logged completion")
						}
					} else {
						if kind == "complete" {
							if err != nil {
								t.Error(err)
							}
						} else {
							assertHandled(t, err)
						}
						if store.count() != 0 {
							t.Error("accepted terminal report did not clean checkpoint")
						}
					}
					if len(backend.failCalls) != wantFail {
						t.Errorf("Fail calls=%d want=%d; no secondary Fail", len(backend.failCalls), wantFail)
					}
				})
			}
		})
	}
}
