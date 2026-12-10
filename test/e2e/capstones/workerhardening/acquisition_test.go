//go:build darwin || linux

package workerhardening

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/fixturephase"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type hardeningScenario struct {
	root    string
	engines map[string]string
	tasks   []string
}

// hardeningScenarioBootConfig is the dispatch configuration for the shared
// scenario tasks. They stay leased through the renewal companion's
// multi-lease window, so their execution timeout derives from it.
func hardeningScenarioBootConfig() dispatch.ConfigSnapshot {
	return dispatch.ConfigSnapshot{DefaultExecutor: "engine-a", ExecutionTimeout: fixturephase.ScenarioExecutionTimeout}
}

func newHardeningScenario(t *testing.T, b hardeningBinaries, n int, recovery ...bool) hardeningScenario {
	defer hardeningPhase(t, "setup")()
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	e2eutil.MarkProjectInitialized(t, root)
	p, err := weftlocal.New(filepath.Join(root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(root))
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
		return registry.HandleRequest(ctx, "hardening-seed", "daemon", method, params)
	}
	inventory := []string{"engine-a", "engine-b"}
	if len(recovery) != 0 && recovery[0] {
		inventory = append(inventory, "engine-held")
	}
	queue := mcp.NewProtocolEnqueuer(invoke, func() []string { return inventory })
	deps := dispatch.Deps{ProjectRoot: root, Enqueuer: queue, AdmissionJournal: admissionstore.New(filepath.Join(root, ".weft", "daemon.db")), Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(p.Store())}, BootConfig: hardeningScenarioBootConfig()}
	create := func(component string, params map[string]any) string {
		params["action"] = "create"
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		data, err := p.HandleRequest(t.Context(), component, raw)
		if err != nil {
			t.Fatal(err)
		}
		var row struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(data, &row); err != nil || row.ID == "" {
			t.Fatalf("create %s: %v %s", component, err, data)
		}
		return row.ID
	}
	project := create("projects", map[string]any{"name": "concurrent native queue"})
	out := hardeningScenario{root: root, engines: make(map[string]string)}
	if len(recovery) != 0 && recovery[0] {
		id := hardeningDispatchPrompt(t, deps, create, project, "retained drain recovery", "critical", "engine-held")
		if err := hardeningWriteFile(filepath.Join(root, "recovery-task.txt"), []byte(id), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if n == 9 {
		id := hardeningDispatchPrompt(t, deps, create, project, "fenced predecessor control", "critical", "engine-a")
		out.engines[id] = "engine-a"
		out.tasks = append(out.tasks, id)
	}
	for i := 0; i < n; i++ {
		engine := "engine-a"
		priority := "low"
		if i%2 == 0 {
			engine = "engine-b"
			priority = "high"
		}
		id := hardeningDispatchPrompt(t, deps, create, project, fmt.Sprintf("independent work %d", i), priority, engine)
		out.engines[id] = engine
		out.tasks = append(out.tasks, id)
	}

	if n == 9 {
		// Queue timestamps can tie. Pick the predecessor fixture from a read-only
		// ordered census; task engine expectations remain the independent inputs.
		db := e2eutil.OpenCapstoneDB(t, filepath.Join(root, ".weft", "sdlc.db"))
		rows, err := db.QueryContext(t.Context(), "SELECT task_id FROM task_queue ORDER BY priority DESC,created_at,id")
		if err != nil {
			t.Fatal(err)
		}
		ordered := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ordered = append(ordered, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if len(ordered) != 10 {
			t.Fatal("seed queue census incomplete")
		}
		fence := ordered[0]
		if err := hardeningWriteFile(filepath.Clean(filepath.Join(root, "fence-control.txt")), []byte(fence), 0600); err != nil {
			t.Fatal(err)
		}
		// Force worker zero to lack the next unfiltered candidate's engine.
		firstEngine := "engine-a"
		if out.engines[ordered[1]] == firstEngine {
			firstEngine = "engine-b"
		}
		if err := hardeningWriteFile(filepath.Clean(filepath.Join(root, "first-engine.txt")), []byte(firstEngine), 0600); err != nil {
			t.Fatal(err)
		}
		delete(out.engines, fence)
		index := slices.Index(out.tasks, fence)
		out.tasks = append(out.tasks[:index], out.tasks[index+1:]...)
	}

	data, err := json.Marshal(out.engines)
	if err != nil {
		t.Fatal(err)
	}
	if err := hardeningWriteFile(filepath.Clean(filepath.Join(root, "engine-oracle.json")), data, 0600); err != nil {
		t.Fatal(err)
	}
	installHardeningProvider(t, b, root)
	return out
}

func installHardeningProvider(t *testing.T, b hardeningBinaries, root string) {
	t.Helper()
	manifestBytes, err := hardeningReadFile(filepath.Clean(b.manifest))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(manifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, ".weft", "plugins", manifest.Name)
	source := filepath.Dir(b.manifest)
	// The public host discovers the real manifest, with a test-owned executable
	// that serves the same native registry. No installed binary participates.
	if err := os.CopyFS(dest, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dest, manifest.Binary)
	executableRoot, err := os.OpenRoot(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = executableRoot.Close() }() // The executable write result is checked below.
	relativeBinary, err := filepath.Rel(dest, binary)
	if err != nil {
		t.Fatal(err)
	}
	if err := executableRoot.MkdirAll(filepath.Dir(relativeBinary), 0700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\numask 077\nexport GO_WORKER_HARDENING_PROVIDER_ACTIVE=1\nexport WEFT_PROJECT_ROOT='" + strings.ReplaceAll(root, "'", "'\\''") + "'\n'" + strings.ReplaceAll(b.provider, "'", "'\\''") + "' -test.run='^TestWorkerHardeningNativeProviderFixture$' -test.count=1\nrc=$?\nprintf '%s\\n' \"$rc\" >> \"$WEFT_PROJECT_ROOT/native-provider-exits\"\nexit \"$rc\"\n"
	if err := executableRoot.WriteFile(relativeBinary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
}

func assertHardeningAssembled(t *testing.T, b hardeningBinaries, f hardeningScenario, receipt hardeningReceipt) {
	t.Helper()
	if receipt.Completed != len(f.tasks) {
		t.Fatalf("completion receipt=%d want=%d", receipt.Completed, len(f.tasks))
	}
	db := e2eutil.OpenCapstoneDB(t, filepath.Join(f.root, ".weft", "sdlc.db"))
	for _, id := range f.tasks {
		var status string
		var attempt int
		if err := db.QueryRowContext(t.Context(), "SELECT status,run_attempt FROM task_queue WHERE task_id=?", id).Scan(&status, &attempt); err != nil {
			t.Fatal(err)
		}
		if status != "completed" || attempt != 1 {
			t.Fatalf("assembled queue status=%s attempt=%d", status, attempt)
		}
	}
	for _, id := range f.tasks[:1] {
		cmd := exec.CommandContext(t.Context(), b.host, "tasks", "get", "--task-id", id)
		cmd.Dir = f.root
		cmd.Env = append(os.Environ(), "WEFT_PROJECT_ROOT="+f.root, "GO_WORKER_HARDENING_PROVIDER_ACTIVE=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("selected race host task read: %v %s", err, out)
		}
		if !strings.Contains(string(out), id) || !strings.Contains(string(out), "completed") {
			t.Fatalf("selected race host did not see completion: %s", out)
		}
	}
	exits, err := hardeningReadFile(filepath.Clean(filepath.Join(f.root, "native-provider-exits")))
	if err != nil {
		t.Fatal("selected host did not join its native provider")
	}
	statuses := strings.Fields(string(exits))
	if len(statuses) == 0 {
		t.Fatal("native provider exit receipts missing")
	}
	for _, status := range statuses {
		if status != "0" {
			t.Fatalf("native provider own exit status=%q", status)
		}
	}
	t.Logf("evidence=Assembled workers=%d completed=%d", receipt.Workers, len(f.tasks))
}
