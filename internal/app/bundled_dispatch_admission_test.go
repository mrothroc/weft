package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/testutil/bundledprereq"
	"wefthq.dev/weft/internal/testutil/processfixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const bundledDispatchWorkflow = processfixture.SingleStageProcessYAML + `gate_bindings:
 - transition: {from: in_progress, to: completed}
   gate: fixture_check
gates: {fixture_check: {}}
`

type bundledDispatchEngine struct{ starts *int }

func (e bundledDispatchEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	(*e.starts)++
	return gate.StageOutput{}, errors.New("fixture engine reached")
}

func TestBundledRuntimeDispatchAdmission(t *testing.T) {
	bundledprereq.RequireRuntimeBinary(t, "../..")
	// For supplementary coverage, run with WEFT_TEST_PLACEHOLDER_EMBED=1 and a placeholder-only embed.
	realPlaceholder := os.Getenv("WEFT_TEST_PLACEHOLDER_EMBED") == "1"
	for _, name := range []string{"dependent", "same-name", "other-owner", "staged"} {
		if realPlaceholder && name == "staged" {
			continue
		}
		for _, placement := range []string{"pool", "adhoc"} {
			t.Run(name+"/"+placement, func(t *testing.T) {
				root := characterizationAppIsolation(t)
				if placement == "adhoc" {
					for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture", "--allow-empty"}} {
						if out, err := exec.CommandContext(t.Context(), "git", args...).CombinedOutput(); err != nil {
							t.Fatalf("prepare fixture repository: %v: %s", err, out)
						}
					}
				}
				pm := plugin.NewPluginManager()
				t.Cleanup(func() { _ = pm.Close() })
				if err := pm.Load(mustDiscoverDispatchBundle(t, root)); err != nil {
					t.Fatal(err)
				}
				if !realPlaceholder && name != "staged" {
					bundle, ok := pm.GetPlugin("weft-local")
					if !ok || bundle.Discovered.Source != plugin.SourceBundled {
						t.Fatal("fixture requires the staged bundle")
					}
					pm.InsertTestMissingBundledRuntime(bundle.Discovered.Manifest)
				}
				provider, store := journalAppProvider(t, root)
				peer := &journalAppTransport{provider: provider, store: store, hostRoot: root}
				owner := "fixture-owner"
				components := map[string]bool{"daemon": true, "storage": true}
				if name == "same-name" || name == "other-owner" {
					components["gates"] = true
				}
				if name == "same-name" {
					owner = "weft-local"
				}
				declarations := make(map[string]*plugin.Component)
				for component := range components {
					declarations[component] = &plugin.Component{Enabled: true}
				}
				declarations["daemon"].Capabilities = []plugin.CapabilityDecl{{Name: "daemon:worker-lifecycle", Trust: "local"}}
				pm.InsertTestPlugin(owner, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceProject, Manifest: &plugin.Manifest{Name: owner, Transport: "stdio", Components: plugin.NewComponentMap(declarations)}}, Transport: peer, State: plugin.StateActive, ActiveComps: components})
				registry := journalFixtureRegistry(t)
				workflows := process.NewProcessProviderFromMap(map[string][]byte{"simple-pipeline": processfixture.SimplePipelineProcessYAML, "fixture-workflow": []byte(bundledDispatchWorkflow)})
				inputs := runtimepath.Capture()
				var err error
				inputs.AuthorityDir, err = os.MkdirTemp(inputs.TempDir, "fixture-issuer-")
				if err != nil {
					t.Fatal(err)
				}
				bindings, err := ResolveDaemonBindings(root, registry, mcp.DispatchDeps{}, nil, nil, plugin.NewComponentRouter(pm), workflows, nil, inputs)
				if err != nil {
					t.Fatal(err)
				}
				starts := 0
				bindings.Deps.Adhoc.EngineFactory = func(string) (executor.RuntimeEngine, error) { return bundledDispatchEngine{&starts}, nil }
				service := mcp.NewDaemonToolWithDeps(registry, bindings.Deps).ForegroundDispatchService(nil)
				input := dispatch.DispatchInput{Placement: placement, EnqueueInput: dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Executor: "engine", Root: root}}
				if placement == "adhoc" {
					input.TaskID, input.Workflow, input.Prompt = "", "fixture-workflow", "fixture work"
				}
				_, err = service.Dispatch(t.Context(), input)
				if name == "dependent" {
					var missing *plugin.BundledPluginBinaryMissingError
					if !errors.As(err, &missing) || missing.ErrorCode() != "BUNDLED_PLUGIN_BINARY_MISSING" || !strings.Contains(err.Error(), `bundled plugin "weft-local" has no embedded runtime binary. Rebuild weft with make build.`) || starts != 0 || peer.calls != 0 {
						t.Fatalf("expected typed refusal before effects, got err=%v queue writes=%d engine starts=%d", err, peer.calls, starts)
					}
				} else if placement == "pool" && (err != nil || peer.calls != 1) || placement == "adhoc" && starts != 1 {
					t.Fatalf("expected admitted run, got err=%v queue writes=%d engine starts=%d", err, peer.calls, starts)
				}
			})
		}
	}
}

func mustDiscoverDispatchBundle(t *testing.T, root string) []plugin.DiscoveredPlugin {
	t.Helper()
	discovered, err := plugin.DiscoverEnabled(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	return discovered
}
