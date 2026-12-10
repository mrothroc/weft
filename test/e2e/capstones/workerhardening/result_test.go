//go:build darwin || linux

package workerhardening

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// The delivered state keeps the canonical input active until the real terminal
// report accepts the retained result. As in the shared two-state fixture, an
// outgoing terminal edge makes lifecycle states reachable without executing them
// on the working-to-delivered run. Workflow dispatch uses the public loader;
// flat dispatch submits a pool prompt.
const hardeningResultWorkflow = `process: {name: recording}
initial: working
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress}
 - {name: working, status_projection: in_progress, executor_action: execute}
 - {name: delivered, terminal: true, terminal_kind: success, terminal_order: 1}
 - {name: completed, terminal: true, terminal_kind: success, terminal_order: 2}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [working, in_progress, completed]}
 - {from: working, to: [delivered]}
 - {from: delivered, to: [todo]}
 - {from: in_progress, to: [completed]}
gate_bindings:
 - transition: {from: working, to: delivered}
   gate: verification
gates:
 verification: {}
`

func hardeningResultSeed(t *testing.T, b hardeningBinaries, runner string) hardeningScenario {
	defer hardeningPhase(t, "setup")()
	t.Helper()
	f := newHardeningScenario(t, b, 0)
	if err := hardeningWriteFile(filepath.Join(f.root, ".weft", "process.yaml"), []byte(hardeningResultWorkflow), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New(filepath.Join(f.root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(f.root))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	registry := pluginserver.NewRegistry()
	pluginserver.RegisterPluginHandlers(registry, p)
	pluginserver.RegisterDaemonWorkerHandlers(registry, p)
	if _, err := pluginserver.RegisterDaemonSchedulerHandlers(registry, p); err != nil {
		t.Fatal(err)
	}
	invoke := func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		return registry.HandleRequest(ctx, "result-seed", "daemon", method, params)
	}
	queue := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine-a", "engine-b"} })
	resolver, err := process.NewProcessResolver(t.Context(), f.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Native completion loads the active workflow even for a prompt lease.
	if active, err := resolver.ActiveProjectWorkflow(); err != nil || active == nil {
		t.Fatalf("result fixture workflow is invalid: %v", err)
	}
	deps := dispatch.Deps{ProjectRoot: f.root, ProcessResolver: resolver, Enqueuer: queue, AdmissionJournal: admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")), Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(p.Store())}, BootConfig: dispatch.ConfigSnapshot{DefaultExecutor: "engine-a", ExecutionTimeout: time.Minute}}
	create := func(component string, params map[string]any) string {
		params["action"] = "create"
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		raw, err = p.HandleRequest(t.Context(), component, raw)
		if err != nil {
			t.Fatal(err)
		}
		var row struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &row) != nil || row.ID == "" {
			t.Fatal("result seed identity missing")
		}
		return row.ID
	}
	project := create("projects", map[string]any{"name": "recording reconciliation"})
	for i := range 8 {
		engine := "engine-a"
		if i%2 == 0 {
			engine = "engine-b"
		}
		title := fmt.Sprintf("result acquisition %d", i)
		input := dispatch.EnqueueInput{Root: f.root, Executor: engine, Model: "fixture-model"}
		if runner == "Flat" {
			deps.TaskCreator = hardeningPromptCreator{create: create, priority: "high"}
			input.Prompt, input.ProjectID = title, project
		} else {
			input.TaskID = create("tasks", map[string]any{"project_id": project, "name": title, "priority": "high"})
		}
		result, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "pool", EnqueueInput: input})
		if err != nil {
			t.Fatal(err)
		}
		id := result.Queue.TaskID
		f.tasks = append(f.tasks, id)
		f.engines[id] = engine
	}
	raw, err := json.Marshal(f.engines)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Join(f.root, "engine-oracle.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return f
}

func hardeningResultArm(t *testing.T, b hardeningBinaries, runner string) {
	defer hardeningCost(t)()
	f := hardeningResultSeed(t, b, runner)
	var receipt hardeningReceipt
	t.Run("Composed", func(t *testing.T) {
		defer hardeningPhase(t, "scenario")()

		receipt = runHardeningCompanion(t, b, b.core, "TestWorkerHardeningResultCompanion", "C/"+runner, f.root)
	})
	if t.Failed() {
		return
	}
	t.Run("Assembled", func(t *testing.T) {
		defer hardeningPhase(t, "assembled")()

		assertHardeningAssembled(t, b, f, receipt)
		raw, err := hardeningReadFile(filepath.Join(f.root, "result-ledger.json"))
		if err != nil {
			t.Fatal(err)
		}
		var ledger struct {
			Runner       string
			Certificates []struct {
				TaskID                       string
				Ref                          *executor.WorkspaceResultRef
				Engines, Completes, Failures int
			}
			Injected, Entry, FrontierAfter, Joined bool
			OrdinarySuccess                        int
			FrontierEpoch                          uint64
		}
		if json.Unmarshal(raw, &ledger) != nil || ledger.Runner != "C/"+runner || !ledger.Injected || !ledger.Entry || !ledger.FrontierAfter || !ledger.Joined || ledger.OrdinarySuccess != 0 || ledger.FrontierEpoch == 0 || len(ledger.Certificates) != 8 {
			t.Fatal("assembled reconciliation proof incomplete")
		}
		seen := map[string]bool{}
		for _, cert := range ledger.Certificates {
			if _, ok := f.engines[cert.TaskID]; !ok || seen[cert.TaskID] || cert.Engines != 1 || cert.Completes != 1 || cert.Failures != 0 || cert.Ref == nil {
				t.Fatal("assembled result acquisition certificate invalid")
			}
			seen[cert.TaskID] = true
			if err := executor.ValidateWorkspaceResultRef(t.Context(), cert.Ref); err != nil {
				t.Fatal("assembled retained result invalid", err)
			}
		}
		t.Logf("evidence=Assembled runner=%s reconciled=1 ordinary_repairs=0 retained_results=8", runner)
	})
}

func hardeningOutcomeArm(t *testing.T, b hardeningBinaries, order string) {
	defer hardeningCost(t)()
	f := hardeningResultSeed(t, b, "Workflow")
	var receipt hardeningReceipt
	t.Run("Composed", func(t *testing.T) {
		defer hardeningPhase(t, "scenario")()

		receipt = runHardeningCompanion(t, b, b.core, "TestWorkerHardeningResultCompanion", "D/"+order, f.root)
	})
	if t.Failed() {
		return
	}
	t.Run("Assembled", func(t *testing.T) {
		defer hardeningPhase(t, "assembled")()

		raw, err := hardeningReadFile(filepath.Join(f.root, "outcome-ledger.json"))
		if err != nil {
			t.Fatal(err)
		}
		var ledger struct {
			Arm, Target                                                                string
			Before, Confirmed, Lost                                                    bool
			LossProofConfirmed                                                         bool
			LossDrain                                                                  *executor.DrainEvidence
			Transitions, DiagnosticsBefore, DiagnosticsAfter                           uint64
			Observers, LossReports, LossAccepted, PermitsBefore, PermitsAfter, Deletes int
			Certificates                                                               []struct {
				TaskID                                string
				Ref                                   *executor.WorkspaceResultRef
				Engines, Completes, Failures, Permits int
			}
		}
		if json.Unmarshal(raw, &ledger) != nil || ledger.Arm != "D/"+order || ledger.Before != (order == "before") || len(ledger.Certificates) != 8 || ledger.Target == "" || ledger.PermitsAfter != 1 {
			t.Fatal("assembled outcome ledger incomplete")
		}
		if ledger.Before {
			if !ledger.LossProofConfirmed || ledger.LossDrain == nil || ledger.LossDrain.State != "proven_drained" || ledger.Confirmed || !ledger.Lost || ledger.Transitions != 0 || ledger.LossAccepted != 1 || ledger.LossReports < 1 || ledger.Observers < 2 || ledger.PermitsBefore != 1 || ledger.Deletes != 0 {
				t.Fatal("assembled preconfirmation loss did not own the outcome")
			}
		} else if !ledger.Confirmed || ledger.Lost || ledger.Transitions != 1 || ledger.DiagnosticsAfter != ledger.DiagnosticsBefore+1 || ledger.Observers != 0 || ledger.LossReports != 0 || ledger.LossAccepted != 0 || ledger.PermitsBefore != 0 || ledger.Deletes != 1 {
			t.Fatal("assembled confirmed outcome changed after late loss")
		}
		completed := f
		completed.tasks = nil
		seen := make(map[string]bool)
		for _, cert := range ledger.Certificates {
			if _, ok := f.engines[cert.TaskID]; !ok || seen[cert.TaskID] || cert.Engines != 1 || cert.Failures != 0 || cert.Permits != 1 {
				t.Fatal("assembled outcome acquisition repeated effects")
			}
			seen[cert.TaskID] = true
			if ledger.Before && cert.TaskID == ledger.Target {
				if cert.Completes != 0 || cert.Ref != nil {
					t.Fatal("assembled early loss acquired a terminal result")
				}
				continue
			}
			if cert.Completes != 1 || cert.Ref == nil {
				t.Fatal("assembled confirmed result missing")
			}
			if err := executor.ValidateWorkspaceResultRef(t.Context(), cert.Ref); err != nil {
				t.Fatal(err)
			}
			completed.tasks = append(completed.tasks, cert.TaskID)
		}
		if !seen[ledger.Target] {
			t.Fatal("assembled target acquisition missing")
		}
		assertHardeningAssembled(t, b, completed, receipt)
		db := e2eutil.OpenCapstoneDB(t, filepath.Join(f.root, ".weft", "sdlc.db"))
		var status string
		var attempt int
		if err := db.QueryRowContext(t.Context(), "SELECT status,run_attempt FROM task_queue WHERE task_id=?", ledger.Target).Scan(&status, &attempt); err != nil {
			t.Fatal(err)
		}
		// Positive loss settlement expires the grant and records drain proof;
		// it does not fabricate a terminal Complete/Fail report for the task.
		if attempt != 1 || !ledger.Before && status != "completed" || ledger.Before && status == "completed" {
			t.Fatalf("assembled target outcome=%s attempt=%d", status, attempt)
		}
		var holds int
		if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM worker_process_holds WHERE task_id=?", ledger.Target).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		if ledger.Before {
			var capacity string
			var proof sql.NullString
			if holds != 1 {
				t.Fatal("native early loss settlement receipt missing")
			}
			if err := db.QueryRowContext(t.Context(), "SELECT capacity_state,retirement_proof_json FROM worker_process_holds WHERE task_id=?", ledger.Target).Scan(&capacity, &proof); err != nil {
				t.Fatal(err)
			}
			// The original proven drain must cross the proxy and settle provider
			// custody, even though authority loss prevents a terminal outcome.
			if capacity != "proven_drained" || !proof.Valid || strings.TrimSpace(proof.String) == "" {
				t.Fatal("native early loss custody missing proven drain retirement proof")
			}
			drain, err := public.DecodeProcessDrain([]byte(proof.String))
			if err != nil || drain.State != "proven_drained" || len(drain.Evidence) == 0 {
				t.Fatal("native early loss retirement proof invalid")
			}
			actual := executor.DrainEvidence{State: drain.State, Evidence: drain.Evidence, Reason: drain.Reason}
			if !executor.SameDrainEvidence(ledger.LossDrain, &actual) {
				t.Fatal("native early loss retirement proof differs from frozen drain")
			}
		} else if holds != 0 {
			t.Fatal("late heartbeat loss reached native capacity settlement")
		}
		t.Logf("evidence=Assembled order=%s workers=8 completed=%d target_status=%s loss_accepted=%d", order, len(completed.tasks), status, ledger.LossAccepted)
	})
}
