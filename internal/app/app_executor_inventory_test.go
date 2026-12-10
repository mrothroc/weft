//go:build unix

package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type inventoryQueue struct{ engine string }

func (q *inventoryQueue) Enqueue(_ context.Context, spec dispatch.LocalQueueSpec) error {
	q.engine = spec.RequiredEngine
	return nil
}

func TestAppOmissionIgnoresNamedOnlyAliases(t *testing.T) {
	old := appLookPath
	appLookPath = func(name string) (string, error) { return "", fmt.Errorf("fixture %s unavailable", name) }
	t.Cleanup(func() { appLookPath = old })
	cfg := daemon.DefaultConfig()
	cfg.Executors = []daemon.ExecutorDefinition{{Name: "alias", Adapter: "claude", MaxConcurrent: 1}}
	registry, err := buildExecutorRegistry(cfg)
	if err != nil {
		t.Fatal(err)
	}
	queue := &inventoryQueue{}
	enqueuer := dispatch.NewLocalEnqueuer(registry, queue)
	for _, name := range []string{"", "alias"} {
		err := enqueuer.SubmitTask(t.Context(), dispatch.EnqueueRequest{TaskID: "item", RequiredEngine: name, Contract: daemonproto.EnqueueContract{ExecutionTimeout: "1m"}})
		if err != nil {
			t.Errorf("engine=%q: inventory must not introduce ambiguity: %v", name, err)
			continue
		}
		want := name
		if want == "" {
			want = "claude"
		}
		if queue.engine != want {
			t.Errorf("selected %q, want %q", queue.engine, want)
		}
	}
	if _, err := registry.Get("alias"); err != nil {
		t.Fatal(err)
	}
}

func TestAppAdhocOmissionRetainsInventory(t *testing.T) {
	old := appLookPath
	appLookPath = func(name string) (string, error) { return "", fmt.Errorf("fixture %s unavailable", name) }
	t.Cleanup(func() { appLookPath = old })
	for _, workflow := range []bool{false, true} {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		writeDaemonYAML(t, root, "executors:\n - {name: alias, adapter: claude, max_concurrent: 1}\n")
		if workflow {
			raw := "process: {name: opaque}\ninitial: alpha\nstates:\n - {name: alpha, executor_action: compose}\n - {name: omega, terminal: true, terminal_kind: success}\ntransitions:\n - {from: alpha, to: [omega]}\n"
			if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
		}
		resolutionGit(t, root, "init", "-q")
		resolutionGit(t, root, "config", "user.name", "Fixture")
		resolutionGit(t, root, "config", "user.email", "fixture@example.invalid")
		resolutionGit(t, root, "add", ".")
		resolutionGit(t, root, "commit", "-qm", "fixture")
		registry, err := loadExecutorRegistry(root)
		if err != nil {
			t.Fatal(err)
		}
		resolver, err := process.NewProcessResolver(t.Context(), root, nil)
		if err != nil {
			t.Fatal(err)
		}
		service := dispatch.NewService(dispatch.Deps{ProjectRoot: root, Registry: registry, ProcessResolver: resolver, ConfigSource: buildDispatchConfigSource(root), Adhoc: &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), ExecutionSettingsVersion: coreexec.ExecutionSettingsVersion, Capabilities: runcomposition.Capabilities{Gates: resolutionGates{}, Prompts: worker.DefaultPromptContextExtractor()}, EngineFactory: runcomposition.EngineFactoryFromRegistry(registry)}})
		cfg, err := service.SnapshotConfig()
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"", "alias"} {
			prepared, err := service.PrepareDispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Executor: name, Prompt: "opaque work"}}, cfg)
			if err != nil {
				t.Errorf("workflow=%v executor=%q: %v", workflow, name, err)
				continue
			}
			prepared.FinalizeSession(t.Context())
		}
	}
}

func TestUnavailableRegistryProtocolCallbackIsSafe(t *testing.T) {
	root := characterizationAppIsolation(t)
	_, router, transport := characterizationAppManager(t, "daemon")
	writeDaemonYAML(t, root, "executors:\n - {name: invalid, adapter: unavailable-fixture, max_concurrent: 1}\n")
	registry, err := loadExecutorRegistry(root)
	resolutionCode(t, err, "STAGE_ENGINE_UNAVAILABLE")
	if registry != nil {
		t.Fatal("failed construction exposed a registry")
	}
	bindings, err := ResolveDaemonBindings(root, registry, mcp.DispatchDeps{}, nil, nil, router, nil, nil, runtimepath.Capture())
	if err != nil {
		t.Fatal(err)
	}
	if !bindings.Router.HasDaemonProvider() || bindings.Deps.LocalEnqueuer == nil {
		t.Fatal("protocol enqueue branch not composed")
	}
	defer func() {
		if value := recover(); value != nil {
			t.Errorf("retained nil callback panicked: %v", value)
		}
	}()
	// Both callback method values are installed on ProtocolEnqueuer. Exercise
	// each one: an omitted wire request only selects automatic inventory.
	for _, names := range []func() []string{registry.RegisteredNames, registry.InventoryNames} {
		if got := names(); len(got) != 0 {
			t.Fatalf("nil registry advertised metadata: %v", got)
		}
	}
	// Empty wire requests still refuse after obtaining metadata, without a provider call.
	if err := bindings.Deps.LocalEnqueuer.SubmitTask(t.Context(), mcp.EnqueueRequest{}); err == nil {
		t.Fatal("empty wire request admitted")
	}
	tool := initExecutors(root, "", mcp.DispatchDeps{}, nil, nil, nil, router, nil, nil, runtimepath.Capture()).daemon
	_, err = tool.ForegroundDispatchService(nil).SnapshotConfig()
	resolutionCode(t, err, "STAGE_ENGINE_UNAVAILABLE")
	if transport.count("enqueue") != 0 {
		t.Fatal("failed execution initialization invoked enqueue")
	}
}
