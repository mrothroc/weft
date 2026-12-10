//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/workspacebinding"
)

type schedulerBudgetGate struct {
	calls      int
	root, task string
}

func (g *schedulerBudgetGate) RunGates(_ context.Context, _ []string, out gate.StageOutput) (*gate.RunResult, error) {
	g.calls++
	input, ok := out.Data.(worker.WorkflowGateInput)
	if !ok || input.Root != g.root || input.TaskID != g.task {
		return nil, errors.New("gate lost the actual worker task/workspace binding")
	}
	return &gate.RunResult{Accepted: false, Results: []gate.GateResult{{GateName: "inspect", Passed: false, Violations: []gate.Violation{{Type: "correctness", Severity: "error", Description: "budget revision still required"}}}}}, nil
}

type schedulerBudgetWorkspace struct {
	*schedulerRetainedWorkspace
	options []executor.ProvisionOpts
}

func (p *schedulerBudgetWorkspace) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	p.options = append(p.options, opts)
	return p.schedulerRetainedWorkspace.Provision(ctx, opts)
}

// This native slice supports the planned aggregate outcome contract; it does
// not stand in for its remaining acknowledgment/provision/report/error arms.
func TestSchedulerProducer_WorkerOutcomeBudgetNative(t *testing.T) {
	// Keep every home-derived destination private even if the invoking process
	// supplied an inherited isolation marker with an unrelated HOME.
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"HOME": home, "USERPROFILE": home, "WEFT_HOME": filepath.Join(home, ".weft"), "WEFT_RUNTIME_DIR": filepath.Join(home, "runtime"), "WEFT_BUNDLED_PLUGIN_CACHE": filepath.Join(home, "cache")} {
		t.Setenv(key, value)
	}
	bindingPath, err := workspacebinding.FilePath()
	if err != nil {
		t.Fatal(err)
	}
	if bindingPath != filepath.Join(home, ".weft", "workspace-bindings.json") {
		t.Fatalf("workspace binding path escaped fixture HOME: %s", bindingPath)
	}

	for _, refused := range []bool{false, true} {
		name := "accepted"
		if refused {
			name = "refused"
		}
		t.Run(name, func(t *testing.T) {
			f, b, lease := schedulerParityLease(t)
			if lease.Contract.RevisionBudget != 10 {
				t.Fatalf("Service changed the run's frozen budget: %d", lease.Contract.RevisionBudget)
			}
			marker := filepath.Join(f.store.WorkflowProjectRoot(), "budget-evidence")
			if err := os.WriteFile(marker, []byte("preserve the budget evidence"), 0600); err != nil {
				t.Fatal(err)
			}
			provisioner := &schedulerBudgetWorkspace{schedulerRetainedWorkspace: &schedulerRetainedWorkspace{root: f.store.WorkflowProjectRoot(), marker: marker}}
			engine, record := schedulerCLIEngine(t, b, "#!/bin/sh\ncat >/dev/null\nprintf 'budget evidence'\n")
			gates := &schedulerBudgetGate{root: provisioner.root, task: lease.TaskID}
			if refused {
				if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_budget_outbox BEFORE INSERT ON pending_escalations BEGIN SELECT RAISE(ABORT,'budget outbox refused'); END`); err != nil {
					t.Fatal(err)
				}
			}
			factory := func(string) (executor.RuntimeEngine, error) { return engine, nil }
			run := worker.NewRunOnceExecutor(worker.RunOnceConfig{Reporter: b, Provisioner: provisioner, EngineFactory: factory, Gates: gates, Workflow: worker.NewWorkflowRunner(b, factory, provisioner, gates), Locker: b, LockerID: "host-worker"})
			observation, err := schedulerRunLease(t.Context(), run, b, lease)
			if observation.Terminal.Kind != executor.TerminalReportEscalate || !observation.Terminal.Attempted || observation.Terminal.Confirmed == refused {
				t.Fatalf("wrong budget disposition: %+v %T %v", observation.Terminal, err, err)
			}
			if refused {
				var report *executor.TerminalReportError
				if !errors.As(err, &report) || report.Report != executor.TerminalReportEscalate {
					t.Fatalf("refused escalation lost typed kind: %T %v", err, err)
				}
			} else {
				var handled *executor.HandledRunError
				if !errors.As(err, &handled) {
					t.Fatalf("accepted escalation lost handled result: %T %v", err, err)
				}
			}
			if len(provisioner.options) != 1 || !provisioner.options[0].Equal(executor.ProvisionOptsFromLease(lease.ToTaskLease())) {
				t.Fatalf("provisioning changed task/acquisition/options: %+v", provisioner.options)
			}
			if provisioner.cleaned != 0 {
				t.Fatal("budget outcome cleaned retained evidence")
			}
			if material, e := os.ReadFile(marker); e != nil || string(material) != "preserve the budget evidence" {
				t.Fatalf("evidence lost: %q %v", material, e)
			}
			record.mu.Lock()
			attempts := len(record.quests)
			record.mu.Unlock()
			if attempts != 11 || gates.calls != 11 {
				t.Fatalf("run budget was not spent once: engine=%d gate=%d", attempts, gates.calls)
			}
			b.mu.Lock()
			order := append([]string(nil), b.order...)
			audits := append([]executor.GateEvaluationRecord(nil), b.audits...)
			b.mu.Unlock()
			reports, auditCount := 0, 0
			for _, op := range order {
				if op == "audit:rejected" {
					auditCount++
				}
				if op == "complete" || op == "escalate" || strings.HasPrefix(op, "fail:") {
					reports++
					if op != "escalate" || auditCount != 11 {
						t.Fatalf("incidental report or unaudited escalation: %v", order)
					}
				}
			}
			if reports != 1 || len(audits) != 11 || auditCount != 11 {
				t.Fatalf("one report/audit sequence lost: %v %+v", order, audits)
			}
			for i, audit := range audits {
				if audit.TaskID != lease.TaskID || audit.Attempt != i+1 || audit.Outcome != "rejected" {
					t.Fatalf("audit identity/ordinal lost: %+v", audit)
				}
			}
			var count int
			var eventRaw []byte
			if e := f.store.DB().QueryRow("SELECT count(*) FROM pending_escalations WHERE task_id=?", lease.TaskID).Scan(&count); e != nil {
				t.Fatal(e)
			}
			want := 1
			if refused {
				want = 0
			}
			if count != want {
				t.Fatalf("budget outbox rows=%d want=%d", count, want)
			}
			var feedback int
			if e := f.store.DB().QueryRow("SELECT count(*) FROM dispatch_lifecycle_receipts WHERE run_id=? AND effect_kind='scheduler_feedback'", lease.Run.RunID).Scan(&feedback); e != nil {
				t.Fatal(e)
			}
			if feedback != want {
				t.Fatalf("budget feedback rows=%d want=%d", feedback, want)
			}
			if refused {
				journal := admissionstore.New(filepath.Join(f.store.WorkflowProjectRoot(), "daemon.db"))
				if n, e := journal.CountSchedulerCapacity(t.Context(), f.store.WorkflowProjectRoot()); e != nil || n != 1 {
					t.Fatalf("refused report falsely retired capacity: %d %v", n, e)
				}
			}
			if !refused {
				if e := f.store.DB().QueryRow("SELECT event_json FROM pending_escalations WHERE task_id=?", lease.TaskID).Scan(&eventRaw); e != nil {
					t.Fatal(e)
				}
				var event executor.EscalationEvent
				if e := json.Unmarshal(eventRaw, &event); e != nil {
					t.Fatal(e)
				}
				if event.TaskID != lease.TaskID || event.Reason != executor.EscalationReasonBudgetExhausted || event.RevisionCount != 10 || event.RevisionBudget != 10 || event.Question == "" {
					t.Fatalf("native budget event lost exact task/counters/question: %+v", event)
				}
				task, e := f.store.GetTask(t.Context(), lease.TaskID)
				if e != nil {
					t.Fatal(e)
				}
				if string(task.Status) != "escalated" || task.ClaimedBy != "" {
					t.Fatalf("escalation did not pause/release its exact task: %+v", task)
				}
				h := newSchedulerHostFixture(t, producerSecondConnection(t, f))
				h.deps.AdmissionJournal = admissionstore.New(filepath.Join(f.store.WorkflowProjectRoot(), "daemon.db"))
				contract, e := h.backend(t).SchedulerDispatchContract(t.Context())
				if e != nil {
					t.Fatal(e)
				}
				if _, e = dispatch.NewService(h.deps).ReconcileScheduler(t.Context(), h.backend(t), contract); e != nil {
					t.Fatal(e)
				}
				if n, e := h.deps.AdmissionJournal.CountSchedulerCapacity(t.Context(), h.root); e != nil || n != 0 {
					t.Fatalf("accepted escalation did not retire exact capacity: %d %v", n, e)
				}
			}
		})
	}
}
