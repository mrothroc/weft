//go:build darwin || linux

package workerhardening

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Ordinary Fail maps to blocked; the active loader must accept that state as
// well as the neighboring successful completion path.
const hardeningStartWorkflow = `process: {name: start}
initial: working
states:
 - {name: todo, claimable: true, claim_target: claimed}
 - {name: claimed}
 - {name: in_progress}
 - {name: working, status_projection: in_progress, executor_action: execute}
 - {name: delivered, terminal: true, terminal_kind: success, terminal_order: 1}
 - {name: completed, terminal: true, terminal_kind: success, terminal_order: 2}
 - {name: blocked, terminal: true, terminal_kind: failure}
transitions:
 - {from: todo, to: [claimed]}
 - {from: claimed, to: [working, in_progress, completed]}
 - {from: working, to: [delivered, blocked]}
 - {from: delivered, to: [todo]}
 - {from: in_progress, to: [completed, blocked]}
`

type hardeningPromptCreator struct {
	create   func(string, map[string]any) string
	priority string
}

func (c hardeningPromptCreator) CreateTask(_ context.Context, project, title, description, _ string) (string, error) {
	return c.create("tasks", map[string]any{"project_id": project, "name": title, "description": description, "priority": c.priority}), nil
}

func hardeningDispatchPrompt(t *testing.T, deps dispatch.Deps, create func(string, map[string]any) string, project, title, priority, engine string) string {
	t.Helper()
	deps.TaskCreator = hardeningPromptCreator{create: create, priority: priority}
	result, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "pool", EnqueueInput: dispatch.EnqueueInput{
		Root: deps.ProjectRoot, Prompt: title, ProjectID: project, Executor: engine, Model: "fixture-model",
	}})
	if err != nil {
		t.Fatal(err)
	}
	return result.Queue.TaskID
}

func hardeningStartSeed(t *testing.T, b hardeningBinaries) hardeningScenario {
	defer hardeningPhase(t, "setup")()
	t.Helper()
	f := newHardeningScenario(t, b, 0)
	if err := hardeningWriteFile(filepath.Join(f.root, ".weft", "process.yaml"), []byte(hardeningStartWorkflow), 0600); err != nil {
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
		return registry.HandleRequest(ctx, "start-seed", "daemon", method, params)
	}
	queue := mcp.NewProtocolEnqueuer(invoke, func() []string {
		return []string{"engine-start", "engine-peer", "engine-unproven", "engine-post-start"}
	})
	resolver, err := process.NewProcessResolver(t.Context(), f.root, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Native completion loads the active workflow even for a prompt lease.
	if active, err := resolver.ActiveProjectWorkflow(); err != nil || active == nil {
		t.Fatalf("start fixture workflow is invalid: %v", err)
	}
	deps := dispatch.Deps{ProjectRoot: f.root, ProcessResolver: resolver, Enqueuer: queue, AdmissionJournal: admissionstore.New(filepath.Join(f.root, ".weft", "daemon.db")), Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(p.Store())}, BootConfig: dispatch.ConfigSnapshot{DefaultExecutor: "engine-peer", ExecutionTimeout: time.Minute}}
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
			t.Fatal("start seed identity missing")
		}
		return row.ID
	}
	project := create("projects", map[string]any{"name": "acknowledged start settlement"})
	modes := make(map[string]string)
	for i := range 10 {
		engine, mode, priority := "engine-peer", "peer", "high"
		switch i {
		case 0:
			engine, mode, priority = "engine-start", "proven", "critical"
		case 1:
			engine, mode, priority = "engine-unproven", "unproven", "low"
		case 2:
			engine, mode, priority = "engine-post-start", "post-start", "low"
		}
		id := hardeningDispatchPrompt(t, deps, create, project, fmt.Sprintf("start boundary %d", i), priority, engine)
		f.tasks = append(f.tasks, id)
		f.engines[id], modes[id] = engine, mode
	}
	raw, err := json.Marshal(modes)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Join(f.root, "start-oracle.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return f
}

func hardeningStartArm(t *testing.T, b hardeningBinaries) {
	defer hardeningCost(t)()
	f := hardeningStartSeed(t, b)
	var receipt hardeningReceipt
	attempted, ready := false, false
	acquire := func(t *testing.T) {
		t.Helper()
		if !attempted {
			attempted = true
			receipt = runHardeningCompanion(t, b, b.start, "TestWorkerHardeningStartCompanion", "A/Start", f.root)
			ready = true
		}
		if !ready {
			t.Fatal("start companion failed; no retry")
		}
	}
	t.Run("Composed", func(t *testing.T) {
		defer hardeningPhase(t, "scenario")()
		acquire(t)
	})
	if t.Failed() {
		return
	}
	t.Run("Assembled", func(t *testing.T) {
		defer hardeningPhase(t, "assembled")()
		// Either evidence selector can run alone; normally the one active run
		// supplies both observations, with no second dispatch or child launch.
		acquire(t)
		data, err := hardeningReadFile(filepath.Join(f.root, "start-ledger.json"))
		if err != nil {
			t.Fatal(err)
		}
		var certs []struct {
			TaskID, Mode, Reason                           string
			Attempts, Grants, Reports, Fails, Completes    int
			Registered, Finished, TrustedCause, TypedCause bool
		}
		if err := json.Unmarshal(data, &certs); err != nil || len(certs) != 10 {
			t.Fatal("assembled start certificate ledger missing", err)
		}
		db := e2eutil.OpenCapstoneDB(t, filepath.Join(f.root, ".weft", "sdlc.db"))
		neighbors := f
		neighbors.tasks = nil
		seen := make(map[string]bool)
		proven, controls := 0, 0
		for _, cert := range certs {
			if _, ok := f.engines[cert.TaskID]; !ok || seen[cert.TaskID] || cert.Attempts != 1 || cert.Grants != 1 || cert.Reports != 1 {
				t.Fatal("assembled start acquisition repeated")
			}
			seen[cert.TaskID] = true
			var status string
			var attempt int
			if err := db.QueryRowContext(t.Context(), "SELECT status,run_attempt FROM task_queue WHERE task_id=?", cert.TaskID).Scan(&status, &attempt); err != nil {
				t.Fatal(err)
			}
			if attempt != 1 {
				t.Fatal("assembled start row was re-leased")
			}
			if cert.Mode == "peer" {
				if status != "completed" || cert.Completes != 1 || cert.Fails != 0 {
					t.Fatal("assembled neighboring start control failed")
				}
				neighbors.tasks = append(neighbors.tasks, cert.TaskID)
				continue
			}
			if status != "failed" || cert.Fails != 1 || cert.Completes != 0 {
				t.Fatal("assembled start ordinary Fail was not settled exactly once")
			}
			var reports int
			var reason string
			if err := db.QueryRowContext(t.Context(), "SELECT count(*),COALESCE(MIN(reason),'') FROM task_status_log WHERE task_id=? AND to_status='blocked'", cert.TaskID).Scan(&reports, &reason); err != nil {
				t.Fatal(err)
			}
			if reports != 1 || reason != cert.Reason {
				t.Fatal("assembled ordinary Fail diagnostic differs from native status history")
			}
			if cert.Mode == "proven" {
				proven++
				if !cert.Registered || !cert.Finished || !cert.TrustedCause || !cert.TypedCause || !strings.HasPrefix(cert.Reason, "START_EXECUTABLE_NOT_FOUND:") {
					t.Fatal("proven NotStarted typed cause was not preserved")
				}
			} else {
				controls++
				if !strings.HasPrefix(cert.Reason, "ENGINE_CRASH:") {
					t.Fatal("unproven or post-start diagnostic changed its ordinary outcome")
				}
			}
		}
		if proven != 1 || controls != 2 || len(neighbors.tasks) != 7 {
			t.Fatal("assembled start controls incomplete")
		}
		assertHardeningAssembled(t, b, neighbors, receipt)
		t.Log("evidence=Assembled arm=A/Start workers=8 failed=3 completed=7 startup_declines=0")
	})
}
