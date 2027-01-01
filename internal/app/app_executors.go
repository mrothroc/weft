package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/google/uuid"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/internal/taskevents"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type executionTools struct {
	resolver           *process.ProcessResolver
	daemon             *mcp.DaemonTool
	engines            *mcp.EnginesTool
	worker             *mcp.WorkerTool
	liveness           *consumerliveness.Reader
	pendingEscalations *escalation.PendingReader
	escalationStore    io.Closer
}

func newExecutionTools(registry *executor.ExecutorRegistry, deps mcp.DaemonToolDeps) executionTools {
	reader := consumerliveness.NewReader(deps.ProjectRoot, deps.ConsumerLiveness, deps.ConsumerLivenessPolicy, deps.ValidateBindings)
	deps.PendingEscalations = deps.PendingEscalationReader()
	store, _ := deps.EscalationProvider.(io.Closer)
	return executionTools{
		resolver:           deps.ProcessResolver,
		pendingEscalations: deps.PendingEscalations,
		escalationStore:    store,
		daemon:             mcp.NewDaemonToolWithDeps(registry, deps),
		engines:            mcp.NewEnginesTool(deps.DaemonInvoke),
		worker:             mcp.NewWorkerToolWithDeps(registry, deps, reader),
		liveness:           reader,
	}
}

// initExecutors creates the executor registry and wires owner-scoped daemon
// dependencies. A binding admission failure is retained as a tool refusal.
// Process discovery is shared with services and excludes disabled plugins.
func initExecutors(projectRoot, adhocSourceRoot string, dispatchDeps mcp.DispatchDeps, sessionBeginner mcp.WorkSessionBeginner, prereqPolicy mcp.PrerequisitePolicyFunc, provenanceReporter provenance.ProvenanceReporter, componentRouter *plugin.ComponentRouter, processProvider process.ProcessProvider, providerErr error, runtimeInputs runtimepath.Inputs) executionTools {
	registry, registryErr := loadExecutorRegistry(projectRoot)
	deps, _, _ := buildDaemonToolDeps(projectRoot, adhocSourceRoot, registry, dispatchDeps, sessionBeginner, prereqPolicy, componentRouter, processProvider, providerErr, runtimeInputs)

	if registryErr != nil {
		// The pending inbox needs the daemon binding independently of registry admission.
		deps.PendingEscalations = deps.PendingEscalationReader()
		slog.Error("execution registry unavailable", "error", registryErr)
		validate := deps.ValidateBindings
		deps.ValidateBindings = func(surface string) error {
			if validate != nil {
				if err := validate(surface); err != nil {
					return err
				}
			}
			return registryErr
		}
	}

	deps.ProvenanceReporter = provenanceReporter

	return newExecutionTools(registry, deps)
}

// appLookPath gates codex/opencode registration on binary availability for
// the in-process surface. It is a test seam: production uses exec.LookPath
// (via the nil default inside the adapter factories).
var appLookPath executor.LookPathFunc

// buildExecutorRegistry registers surface-specific factories, then loads the
// shared catalogue. A declared profile failure never exposes a partial registry.
func buildExecutorRegistry(cfg *daemon.Config) (*executor.ExecutorRegistry, error) {
	registry := executor.NewExecutorRegistry()
	builtins.Register(registry, builtins.Options{
		Surface:  builtins.SurfaceInProcess,
		LookPath: appLookPath,
	})

	if err := cfg.LoadExecutorCatalog(registry, daemon.AppInventory); err != nil {
		return nil, err
	}
	return registry, nil
}

func loadExecutorRegistry(projectRoot string) (*executor.ExecutorRegistry, error) {
	cfg, err := daemon.LoadConfig(projectRoot)
	if err != nil {
		return nil, err
	}
	return buildExecutorRegistry(cfg)
}

// buildDispatchConfigSource returns the per-dispatch config source: a closure
// over projectRoot that re-reads daemon.yaml through the SAME daemon.LoadConfig
// parser the desktop notifier uses (there is no second parser). It is extracted
// from buildDaemonToolDeps so a test can drive it directly with a real
// daemon.yaml on disk.
func buildDispatchConfigSource(projectRoot string) mcp.DispatchConfigSource {
	return func() (mcp.DispatchConfigSnapshot, error) {
		cfg, err := daemon.LoadConfig(projectRoot)
		if err != nil {
			return mcp.DispatchConfigSnapshot{}, err
		}
		if err := cfg.ValidateDefaultExecutor(); err != nil {
			return mcp.DispatchConfigSnapshot{}, err
		}
		return mcp.DispatchConfigSnapshot{
			DefaultExecutor:     cfg.DefaultExecutor,
			AllowCrossDirectory: cfg.Worker.CrossDirectoryAllowed(),
			ExecutorDefaults:    cfg.ExecutionDefaults(),
			// The per-attempt execution cap rides the enqueue/redispatch
			// contract. It is the lease-contract limit enforced by core/executor,
			// distinct from cfg.SessionTimeout.
			ExecutionTimeout: cfg.ExecutionTimeout,
		}, nil
	}
}

// buildDaemonToolDeps wires local daemon dependencies, including local event and
// worker discovery, dispatch dependencies, protocol enqueue, and process resolving.
//
// The shared process provider already excludes disabled plugins.
func buildDaemonToolDeps(projectRoot, adhocSourceRoot string, registry *executor.ExecutorRegistry, dispatchDeps mcp.DispatchDeps, sessionBeginner mcp.WorkSessionBeginner, prereqPolicy mcp.PrerequisitePolicyFunc, componentRouter *plugin.ComponentRouter, processProvider process.ProcessProvider, providerErr error, runtimeInputs runtimepath.Inputs) (mcp.DaemonToolDeps, *mcp.LocalWorkerLister, taskevents.Subscriber) {
	bindings, err := ResolveDaemonBindings(projectRoot, registry, dispatchDeps, sessionBeginner, prereqPolicy, componentRouter, processProvider, providerErr, runtimeInputs)
	if err != nil {
		return mcp.DaemonToolDeps{ValidateBindings: func(string) error { return err }}, nil, nil
	}
	if adhocSourceRoot != "" && bindings.Deps.Adhoc != nil {
		bindings.Deps.Adhoc.SourceRoot = adhocSourceRoot
	}
	return bindings.Deps, bindings.LocalWorkerLister, bindings.LocalSubscriber
}

// newDaemonInvoke builds the single mcp.DaemonInvoke closure the protocol-backed
// daemon-tool clients use to reach the daemon component over the stdio protocol.
// It marshals a transport Request (component "daemon", fresh request ID), calls
// RouteDaemon, and maps a protocol error to a Go error. The result bytes are
// returned for the caller to decode. This is the host-side seam referenced in
// docs/architecture/daemon-stdio-protocol.md.
func newDaemonInvoke(router *plugin.ComponentRouter) mcp.DaemonInvoke {
	pinned, bindingErr := ResolveDaemonRouting(router)
	router = pinned
	return func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		if bindingErr != nil {
			return nil, bindingErr
		}
		if router == nil {
			return nil, fmt.Errorf("daemon component unavailable: no router configured")
		}
		resp, err := router.RouteDaemon(ctx, &plugin.Request{
			Type:      plugin.TypeRequest,
			Component: "daemon",
			Method:    method,
			Params:    params,
			RequestID: uuid.NewString(),
		})
		if err != nil {
			return nil, err
		}
		return daemonproto.DecodeDaemonResponse(method, resp)
	}
}

// Neutral workspace-upload error codes the active workspace provider emits over
// the component protocol. The composition root is the single seam that imports
// both internal/plugin and internal/mcp, so it translates a provider's neutral
// code into the host's neutral retry classification — no provider transport
// vocabulary leaks into either generic package.
const (
	uploadErrCodeTooLarge  = "workspace_too_large"
	uploadErrCodeTransient = "workspace_upload_transient"
	uploadErrCodeRefresh   = "workspace_upload_refresh"
)

// pluginUploaderAdapter translates provider error codes into the host retry classification.
type pluginUploaderAdapter struct {
	uploader *plugin.PluginWorkspaceUploader
}

func (a *pluginUploaderAdapter) Upload(ctx context.Context, taskID, projectRoot string) (*coreproto.WorkspaceUploadResult, error) {
	result, err := a.uploader.Upload(ctx, taskID, projectRoot)
	if err != nil {
		return nil, translateUploadError(err)
	}
	return &coreproto.WorkspaceUploadResult{
		ArtifactURI:     result.ArtifactURI,
		SHA256:          result.SHA256,
		ProviderOptions: result.ProviderOptions,
	}, nil
}

// translateUploadError maps a provider's neutral upload error code onto the
// host's neutral error contract: the over-size sentinel, an immediate-retry
// classification (the provider refreshed a credential/destination), a
// backoff-retry classification (transient transport error), or — for any
// unrecognized code — the original error (non-retryable).
func translateUploadError(err error) error {
	var pe *plugin.WorkspaceUploadError
	if !errors.As(err, &pe) {
		return err
	}
	switch pe.Code {
	case uploadErrCodeTooLarge:
		return mcp.ErrWorkspaceTooLarge
	case uploadErrCodeRefresh:
		return mcp.NewRetryableUploadError("workspace-upload provider requested a refreshed upload", true, true)
	case uploadErrCodeTransient:
		return mcp.NewRetryableUploadError("workspace-upload provider reported a transient failure", true, false)
	default:
		return err
	}
}

// registryLister adapts ExecutorRegistry to process.ExecutorLister.
type registryLister struct {
	registry *executor.ExecutorRegistry
}

func (r *registryLister) ListExecutorProfiles() []process.ExecutorProfile {
	infos := r.registry.List()
	profiles := make([]process.ExecutorProfile, 0, len(infos))
	for _, info := range infos {
		var strengths []string
		if info.Profile != nil {
			strengths = info.Profile.Strengths
		}
		profiles = append(profiles, process.ExecutorProfile{
			Name:      info.Name,
			Strengths: strengths,
		})
	}
	return profiles
}

func initProjectlessExecutors(provider process.ProcessProvider, providerErr error, inputs runtimepath.Inputs, refusal *plugin.ProtocolError) executionTools {
	registry, registryErr := loadExecutorRegistry(inputs.Home)
	bindings, err := ResolveDaemonBindings("", registry, mcp.DispatchDeps{}, nil, nil, nil, provider, providerErr, inputs)
	if err != nil || registryErr != nil {
		bindings.Deps.ValidateBindings = func(string) error { return errors.Join(err, registryErr) }
	}
	bindings.Deps.DispatchConfigSource = buildDispatchConfigSource(inputs.Home)
	tools := newExecutionTools(registry, bindings.Deps)
	tools.daemon.SetNoProjectStore(refusal)
	return tools
}
