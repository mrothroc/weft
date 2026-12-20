//go:build unix

package e2eutil

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

// NativeProvider composes real registered handlers, storage, gates and engine
// adapters in the test process. Its transport forwards canonical protocol DTOs;
// it implements neither authority decisions nor provider algorithms.
type NativeProvider struct {
	Root         string
	Plugin       *weftlocal.Plugin
	Registry     *pluginserver.Registry
	Router       *plugin.ComponentRouter
	Capabilities runcomposition.Capabilities
	Engines      *iexecutor.ExecutorRegistry
	Deps         dispatch.Deps
	Terminals    chan string
}

type nativeProviderTransport struct{ provider *NativeProvider }

func (p nativeProviderTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	raw, err := p.provider.Registry.HandleRequest(ctx, req.RequestID, req.Component, req.Method, req.Params)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{Result: raw}, nil
}
func (nativeProviderTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (nativeProviderTransport) Close() error { return nil }

func NewNativeProvider(t *testing.T, root, enginePath string, envAllowlist []string) *NativeProvider {
	t.Helper()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	// Mirror the production composition root (cmd/weft-local), which always
	// supplies captured runtime inputs: managed gates derive private paths such as
	// the host Go cache from them, and a zero Inputs cannot resolve a layout.
	p, err := weftlocal.New(filepath.Join(root, ".weft", "sdlc.db"), weftlocal.WithProjectRoot(root), weftlocal.WithRuntimeInputs(runtimepath.Capture()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	f := &NativeProvider{Root: root, Plugin: p, Registry: pluginserver.NewRegistry(), Terminals: make(chan string, 128)}
	pluginserver.RegisterPluginHandlers(f.Registry, p)
	pluginserver.RegisterGateHandlers(f.Registry, p)
	pluginserver.RegisterWorkflowHandlers(f.Registry, p)
	pluginserver.RegisterDocsSkillsDaemonHandlers(f.Registry)
	pluginserver.RegisterDaemonWorkerHandlers(f.Registry, p)
	pluginserver.RegisterDaemonCostHandlers(f.Registry, p)
	pluginserver.RegisterDaemonRetryHandlers(f.Registry, p)
	pluginserver.RegisterDaemonPromptHandlers(f.Registry, p)
	for _, register := range []func(*pluginserver.Registry, *weftlocal.Plugin) ([]string, error){
		pluginserver.RegisterStorageHandlers,
		pluginserver.RegisterDaemonLockHandlers,
		pluginserver.RegisterDaemonSchedulerHandlers,
		pluginserver.RegisterDaemonDispatchHandlers,
		pluginserver.RegisterDaemonDispatchMCPHandlers,
		pluginserver.RegisterDaemonLifecycleHandlers,
	} {
		if _, err := register(f.Registry, p); err != nil {
			t.Fatal(err)
		}
	}
	manifestBytes, err := os.ReadFile(filepath.Join(FindRepoRoot(), "internal", "plugin", "bundled", "staged", "weft-local", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(manifestBytes)
	if err != nil {
		t.Fatal(err)
	}
	manager := plugin.NewPluginManager()
	manager.InsertTestPlugin("weft-local", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceProject}, Transport: nativeProviderTransport{f}, State: plugin.StateActive, ActiveComps: map[string]bool{"daemon": true, "gates": true, "storage": true}})
	f.Router = plugin.NewComponentRouter(manager)
	f.Capabilities = runcomposition.NewCapabilities(f.Router)
	f.Engines = iexecutor.NewExecutorRegistry()
	builtins.Register(f.Engines, builtins.Options{Surface: builtins.SurfaceWorker, ProjectRoot: root, LookPath: func(name string) (string, error) {
		if name == "codex" {
			return enginePath, nil
		}
		return "", os.ErrNotExist
	}})
	if err := f.Engines.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "codex", Adapter: "codex", Model: "fixture-model", MaxConcurrent: 2, EnvAllowlist: envAllowlist}}); err != nil {
		t.Fatal(err)
	}
	q := mcp.NewProtocolEnqueuer(f.Call, func() []string { return []string{"codex"} })
	resolver, err := process.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	reads := NativeReads{Provider: f}
	f.Deps = dispatch.Deps{ProjectRoot: root, Enqueuer: q, AdmissionJournal: admissionstore.New(filepath.Join(root, ".weft", "daemon.db")), Registry: f.Engines, Hydration: &dispatch.DispatchDeps{Hydrator: runtimeexecutor.NewHydrator(p.Store()), Lifecycle: reads}, ProcessResolver: resolver, WorkflowStartStateResolver: reads, BootConfig: dispatch.ConfigSnapshot{DefaultExecutor: "codex", ExecutionTimeout: 30 * time.Second, ExecutorDefaults: f.Engines.ExecutionDefaults()}}
	f.Deps.PrerequisitePolicy = func(ctx context.Context, task dispatch.DispatchTask, force bool) (dispatch.PrerequisiteResult, error) {
		var out daemon.PrerequisiteCheckResult
		err := reads.policy(ctx, dispatch.SchedulerSelectionFromContext(ctx), daemon.MethodPrerequisiteCheck, daemon.PrerequisiteCheckParams{TaskID: task.ID, Force: force}, &out)
		return dispatch.PrerequisiteResult{MayBegin: out.MayBegin, Reason: out.Reason}, err
	}
	return f
}

func (f *NativeProvider) Call(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	const requestID = "native-fixture"
	data, err := f.Registry.HandleRequest(ctx, requestID, "daemon", method, raw)
	var pe *transport.ProtocolError
	if errors.As(err, &pe) && !pe.HasValidatedErrorEvidence() {
		encoded, marshalErr := json.Marshal(transport.Response{Type: transport.TypeResponse, RequestID: requestID, Error: pe})
		if marshalErr != nil {
			return nil, marshalErr
		}
		pe.CaptureResponseErrorWire(encoded, requestID)
		safe := &transport.ProtocolError{Code: pe.Code, Message: pe.Message, Details: pe.Details}
		pe.CopyValidatedErrorEvidence(safe, func(wire []byte, id string) bool {
			var response transport.Response
			return jsonstrict.Decode(wire, &response) == nil && response.Type == transport.TypeResponse && response.RequestID == id
		})
		err = safe
	}
	return data, err
}

func (f *NativeProvider) Producer(parallel int) (*daemon.Producer, error) {
	return daemon.NewProducer(daemon.Config{MaxConcurrent: parallel, DispatchInterval: 100 * time.Millisecond, DrainTimeout: time.Second}, daemon.ProducerDeps{Service: dispatch.NewService(f.Deps), Backend: f.Deps.Enqueuer.(dispatch.SchedulerBackend), Scope: weftlocal.NewSDLCScopeProvider(f.Plugin.Store())})
}
