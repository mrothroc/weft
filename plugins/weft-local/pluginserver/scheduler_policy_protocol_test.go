package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestSchedulerProducer_PolicyProtocolCarrier(t *testing.T) {
	f, deps, selected := schedulerServiceFixture(t, nil)
	root := deps.ProjectRoot
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(schedulerCursorWorkflow), 0600); err != nil {
		t.Fatal(err)
	}
	provider, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	backend, err := newDaemonDispatchMCPBackend(provider)
	if err != nil {
		t.Fatal(err)
	}
	transport := plugin.NewEmbeddedTransport()
	t.Cleanup(func() {
		if err := transport.Close(); err != nil {
			t.Error(err)
		}
	})
	expected := daemonproto.SchedulerDispatchSelection{Origin: daemonproto.SchedulerDispatchOrigin{ProviderNamespace: selected.ProviderNamespace, RepoRoot: root, WorkKey: selected.Grant.Item.Key, OccurrenceID: selected.OccurrenceID, AdmissionKey: selected.AdmissionKey}, Source: selected.Grant.Acquisition}
	seen := map[string]bool{}
	for method, handler := range map[string]MethodHandler{
		daemon.MethodTaskGet:                         backend.handleTaskGet,
		daemon.MethodTaskProjectProcessName:          backend.handleTaskProjectProcessName,
		daemon.MethodTaskDispatchConfig:              backend.handleTaskDispatchConfig,
		daemon.MethodHydrateTask:                     backend.handleHydrateTask,
		daemonproto.MethodSchedulerDispatchReconcile: (&daemonSchedulerBackend{store: backend.store, policy: backend}).handleSchedulerDispatchReconcile,
	} {
		if err = transport.RegisterHandler("daemon", method, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			if method == daemonproto.MethodSchedulerDispatchReconcile {
				query, err := daemonproto.DecodeSchedulerDispatchReconcileParams(raw)
				if err != nil {
					return nil, err
				}
				if query.Policy == nil {
					t.Fatal("policy query missing")
				}
				if !reflect.DeepEqual(query.Policy.Selection, expected) {
					t.Errorf("%s changed selection: %+v", query.Policy.Kind, query.Policy.Selection)
				}
				seen[query.Policy.Kind] = true
			}
			return handler(ctx, raw)
		}); err != nil {
			t.Fatal(err)
		}
	}
	manager := plugin.NewPluginManager()
	manager.InsertTestPlugin("native-policy", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "native-policy"}, Source: plugin.SourceProject}, Transport: transport, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true}})
	router := plugin.NewComponentRouter(manager)
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps.ProcessResolver = resolver
	deps.Hydration = &dispatch.DispatchDeps{Lifecycle: pluginruntime.NewProtocolDispatchLifecycle(router), Hydrator: pluginruntime.NewProtocolHydrator(router)}
	deps.PrerequisitePolicy = pluginruntime.NewProtocolPrerequisitePolicy(router)
	deps.WorkflowStartStateResolver = pluginruntime.NewProtocolWorkflowStartStateResolver(router)
	prepared, err := dispatch.NewService(deps).PrepareSchedulerDispatch(t.Context(), dispatch.EnqueueInput{Executor: "engine", Workflow: "scheduler-cursor"}, selected, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.FinalizeSession(t.Context())
	if _, err = prepared.Submit(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, lease := schedulerHostWorker(t, f)
	if !seen[daemon.MethodPrerequisiteCheck] || !seen[daemonproto.MethodWorkflowStartState] {
		t.Fatalf("shared Service did not call both real protocol policy readers: %v", seen)
	}
	if lease.Workflow == nil || lease.Workflow.StartState != "todo" {
		t.Fatalf("preclaim mapping did not reach worker: %+v", lease.Workflow)
	}
}
