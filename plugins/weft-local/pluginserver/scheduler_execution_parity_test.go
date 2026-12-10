//go:build unix

package pluginserver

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

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

const schedulerParityWorkflow = `process: {name: scheduler-parity}
initial: claimed
states:
 - {name: claimed}
 - {name: in_progress, executor_action: execute}
 - {name: completed, terminal: true, terminal_kind: success}
 - {name: escalated, terminal: true, terminal_kind: failure}
transitions:
 - {from: claimed, to: [in_progress]}
 - {from: in_progress, to: [completed]}
gate_bindings:
 - {transition: {from: in_progress, to: completed}, gate: inspect, auto: true}
gates: {inspect: {}}
universal_transitions: [escalated]
`

type schedulerParityGates struct{ calls int }

func (g *schedulerParityGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	r := &gate.RunResult{Accepted: true}
	result := gate.GateResult{GateName: "inspect", Passed: g.calls > 1}
	if !result.Passed {
		result.Violations = []gate.Violation{{Type: "correctness", Severity: "error", Description: "preserve the exact rejected finding"}}
	}
	r.Merge(result)
	return r, nil
}

type schedulerParityHydrator struct {
	reads      adhocReadPorts
	nilContext bool
}

func (h schedulerParityHydrator) Hydrate(ctx context.Context, args map[string]any) (*iexecutor.Quest, error) {
	q, err := h.reads.Hydrate(ctx, args)
	if err == nil && h.nilContext {
		q.Context.Extra = nil
	}
	return q, err
}
func schedulerParityLease(t *testing.T, nilContext ...bool) (*redispatchFixture, *schedulerExecutionBridge, daemonproto.WorkerLeaseResult) {
	return schedulerConfiguredWorkflowLease(t, schedulerParityWorkflow, dispatch.ConfigSnapshot{}, nilContext...)
}
func schedulerConfiguredWorkflowLease(t *testing.T, workflow string, cfg dispatch.ConfigSnapshot, nilContext ...bool) (*redispatchFixture, *schedulerExecutionBridge, daemonproto.WorkerLeaseResult) {
	t.Helper()
	f, deps, selected := schedulerServiceFixture(t, nil)
	root := deps.ProjectRoot
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(workflow), 0600); err != nil {
		t.Fatal(err)
	}
	status := "in_progress"
	if _, err := f.store.UpdateRelease(t.Context(), f.releaseID, model.UpdateRelease{Status: &status}); err != nil {
		t.Fatal(err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	backend, err := newDaemonDispatchMCPBackend(plugin)
	if err != nil {
		t.Fatal(err)
	}
	reads := adhocReadPorts{backend: backend}
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps.ProcessResolver = resolver
	deps.WorkflowStartStateResolver = reads
	deps.Hydration = &dispatch.DispatchDeps{Lifecycle: reads, Hydrator: schedulerParityHydrator{reads: reads, nilContext: len(nilContext) > 0 && nilContext[0]}}
	deps.PrerequisitePolicy = func(ctx context.Context, task dispatch.DispatchTask, force bool) (dispatch.PrerequisiteResult, error) {
		row, e := f.store.GetTask(ctx, task.ID)
		if e != nil {
			return dispatch.PrerequisiteResult{}, e
		}
		r, e := backend.prerequisites.CheckPrerequisites(ctx, row, force)
		return dispatch.PrerequisiteResult{MayBegin: r.MayBegin, Reason: r.Reason}, e
	}
	prepared, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine", Workflow: "scheduler-parity"}, selected, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	workerBackend, lease := schedulerHostWorker(t, f)
	if lease.Workflow == nil {
		t.Fatal("Service did not freeze a workflow")
	}
	bridge := &schedulerExecutionBridge{b: workerBackend}
	bridge.mark("ack") // schedulerHostWorker awaited the native acknowledgement above.
	return f, bridge, lease
}

func TestSchedulerProducer_NormalizationPins(t *testing.T) {
	for _, mode := range []string{"hydrated_context", "nil_context"} {
		t.Run(mode, func(t *testing.T) {
			f, b, lease := schedulerParityLease(t, mode == "nil_context")
			engine, record := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'previous engine output'\n")
			_, err := schedulerRunLease(t.Context(), schedulerExecutionRunner(t, b, engine, &schedulerParityGates{}, f.store.WorkflowProjectRoot()), b, lease)
			if err != nil {
				t.Fatal(err)
			}
			record.mu.Lock()
			defer record.mu.Unlock()
			if len(record.quests) != 2 {
				t.Fatalf("engine attempts=%d", len(record.quests))
			}
			var next iexecutor.Quest
			if err = json.Unmarshal(record.quests[1], &next); err != nil {
				t.Fatal(err)
			}
			if next.Context.Extra == nil {
				t.Fatal("worker context remains nil")
			}
			if next.Revision == nil || next.Revision.Attempt != 1 || next.Revision.GateName != "inspect" || next.Revision.PriorOutputSummary != "previous engine output" || len(next.Revision.Findings) != 1 || next.Revision.Findings[0].Message != "preserve the exact rejected finding" || next.Revision.Findings[0].Severity != "error" || next.Revision.Findings[0].Category != "correctness" {
				t.Fatalf("next spec lost exact revision: %+v", next.Revision)
			}
			// Keep the literal semantic pin independent of the retry implementation.
			prompt := record.prompts[1]
			for _, literal := range []string{"BEGIN REVIEW DATA", "preserve the exact rejected finding", "correctness", "error", "previous engine output", "inspect"} {
				if !strings.Contains(prompt, literal) {
					t.Fatalf("next rendered prompt lost %q: %s", literal, prompt)
				}
			}
			b.mu.Lock()
			defer b.mu.Unlock()
			if len(b.audits) != 2 || b.audits[0].Outcome != "rejected" || b.audits[1].Outcome != "passed" || b.audits[0].Attempt != 1 || b.audits[1].Attempt != 2 {
				t.Fatalf("audits=%+v", b.audits)
			}
			want := []string{"ack", "engine", "audit:rejected", "engine", "audit:passed", "complete"}
			if !reflect.DeepEqual(b.order, want) {
				t.Fatalf("audit acknowledgement order=%v want=%v", b.order, want)
			}
			payload, marshalErr := json.Marshal(map[string]any{"mode": mode, "quests": []json.RawMessage{record.quests[0], record.quests[1]}, "prompts": record.prompts, "audits": b.audits, "order": b.order})
			if marshalErr != nil {
				t.Fatal(marshalErr)
			}
			t.Logf("PARITY_JSON %s", payload)
			t.Logf("PARITY_AFTER quests=%s next_prompt=%q audits=%+v order=%v", record.quests, prompt, b.audits, b.order)
		})
	}
}

func TestSchedulerProducer_AuditRefusalStopsRun(t *testing.T) {
	for _, mode := range []string{"store_refusal", "lost_ack", "blocked_ack"} {
		t.Run(mode, func(t *testing.T) {
			f, b, lease := schedulerParityLease(t)
			if mode == "store_refusal" {
				if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_scheduler_audit BEFORE INSERT ON task_progress WHEN json_extract(NEW.notes,'$.kind')='gate_evaluation' BEGIN SELECT RAISE(ABORT,'audit store refusal'); END`); err != nil {
					t.Fatal(err)
				}
			}
			entered, release := make(chan struct{}), make(chan struct{})
			if mode != "store_refusal" {
				b.audit = func(ctx context.Context, r executor.GateEvaluationRecord, next func() error) error {
					if err := next(); err != nil {
						return err
					}
					if r.Outcome == "rejected" {
						if mode == "lost_ack" {
							return errors.New("native audit committed; acknowledgement lost")
						}
						close(entered)
						select {
						case <-release:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
					return nil
				}
			}
			engine, record := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'previous engine output'\n")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, e := schedulerRunLease(ctx, schedulerExecutionRunner(t, b, engine, &schedulerParityGates{}, f.store.WorkflowProjectRoot()), b, lease)
				done <- e
			}()
			if mode == "blocked_ack" {
				select {
				case <-entered:
				case e := <-done:
					t.Fatalf("ended before audit acknowledgement barrier: %v", e)
				case <-time.After(10 * time.Second):
					cancel()
					<-done
					t.Fatal("audit barrier not reached")
				}
				record.mu.Lock()
				attempts := len(record.quests)
				record.mu.Unlock()
				b.mu.Lock()
				trace := append([]string(nil), b.order...)
				b.mu.Unlock()
				if attempts != 1 || !reflect.DeepEqual(trace, []string{"ack", "engine"}) {
					cancel()
					<-done
					t.Fatalf("progress before native audit acknowledgement: attempts=%d order=%v", attempts, trace)
				}
				select {
				case e := <-done:
					t.Fatalf("worker returned before acknowledgement: %v", e)
				default:
				}
				close(release)
			}
			var err error
			select {
			case err = <-done:
			case <-time.After(10 * time.Second):
				cancel()
				<-done
				t.Fatal("audit run did not finish")
			}
			record.mu.Lock()
			defer record.mu.Unlock()
			b.mu.Lock()
			defer b.mu.Unlock()
			if mode == "blocked_ack" {
				if err != nil || len(record.quests) != 2 || !reflect.DeepEqual(b.order, []string{"ack", "engine", "audit:rejected", "engine", "audit:passed", "complete"}) {
					t.Fatalf("acknowledged audit did not resume in order: attempts=%d order=%v error=%v", len(record.quests), b.order, err)
				}
				t.Logf("PARITY_AFTER audit_blocked before_ack_attempts=1 before_ack_reports=0 after_ack_order=%v", b.order)
				return
			}
			var recovery *executor.GateEvaluationRecoveryError
			if !errors.As(err, &recovery) {
				t.Fatalf("audit refusal lost typed recovery: %T %v", err, err)
			}
			if len(record.quests) != 1 || len(b.audits) != 0 || !reflect.DeepEqual(b.order, []string{"ack", "engine"}) {
				t.Fatalf("audit refusal allowed progress: quests=%d audits=%v order=%v", len(record.quests), b.audits, b.order)
			}
			t.Logf("PARITY_AFTER audit_refusal mode=%s typed_recovery=true attempts=1 reports=0 order=%v prompt=%q", mode, b.order, record.prompts[0])
		})
	}
}

type schedulerUnavailableGates struct{}

func (schedulerUnavailableGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return nil, &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: errors.New("offline")}
}
func TestSchedulerProducer_GateUnavailableAudit(t *testing.T) {
	f, b, lease := schedulerParityLease(t)
	engine, record := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'previous engine output'\n")
	_, err := schedulerRunLease(t.Context(), schedulerExecutionRunner(t, b, engine, schedulerUnavailableGates{}, f.store.WorkflowProjectRoot()), b, lease)
	var handled *executor.HandledRunError
	if !errors.As(err, &handled) {
		t.Fatalf("unavailable gate did not reach accepted policy terminal: %T %v", err, err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	record.mu.Lock()
	defer record.mu.Unlock()
	if len(record.quests) != 1 || len(b.audits) != 1 {
		t.Fatalf("attempts=%d audits=%+v", len(record.quests), b.audits)
	}
	r := b.audits[0]
	if r.Outcome != "unavailable" || r.Passed || r.PolicyAction != "escalate" || r.UnavailabilityClass != gate.UnavailabilityUnavailable || r.UnavailableReason != "transport_failure" {
		t.Fatalf("unavailable audit lost semantics: %+v", r)
	}
	if !reflect.DeepEqual(b.order, []string{"ack", "engine", "audit:unavailable", "escalate"}) {
		t.Fatalf("escalation preceded audit acknowledgement: %v", b.order)
	}
	t.Logf("PARITY_AFTER unavailable audit=%+v order=%v", r, b.order)
}
