// Host composition pins daemon dependencies to component owners. It never infers
// ownership from credentials or task data; missing required capabilities and
// changed owner bindings are refusals.

package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"wefthq.dev/weft/internal/worker/runtimepath"

	coreexecutor "wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/environmentreport"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/taskevents"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

// daemonEscalationProvider is an existing-only opener seam for read isolation tests.
var daemonEscalationProvider = func(path string) daemonesc.EscalationProvider { return daemonesc.NewLazyStore(path) }

// DaemonBindings holds the concrete boot-time daemon dependencies and admission.
type DaemonBindings struct {
	Deps              mcp.DaemonToolDeps
	Router            *plugin.ComponentRouter
	Mode              DaemonOwnerMode
	LocalWorkerLister *mcp.LocalWorkerLister
	LocalSubscriber   taskevents.Subscriber
}

// ResolveDaemonBindings composes dependencies from capability owners. Auth
// values configure providers and are deliberately absent from this signature.
func ResolveDaemonBindings(projectRoot string, registry *executor.ExecutorRegistry, dispatchDeps mcp.DispatchDeps, sessionBeginner mcp.WorkSessionBeginner, prereqPolicy mcp.PrerequisitePolicyFunc, componentRouter *plugin.ComponentRouter, processProvider process.ProcessProvider, providerErr error, runtimeInputs runtimepath.Inputs) (DaemonBindings, error) {
	var err error
	componentRouter, err = ResolveDaemonRouting(componentRouter)
	if err != nil {
		return DaemonBindings{}, err
	}
	mode, err := ResolveDaemonOwner(componentRouter, projectRoot)
	if err != nil {
		return DaemonBindings{}, err
	}
	check := func(surface string) error {
		if err := componentRouter.ValidateBindings(surface); err != nil {
			return err
		}
		switch surface {
		case dispatch.ManagedRunAdmissionSurface:
			return componentRouter.Manager().RequireBundledRuntime("daemon", "storage", "gates")
		case dispatch.WorkflowRunAdmissionSurface:
			return componentRouter.Manager().RequireBundledRuntime("gates")
		default:
			return nil
		}
	}
	// Protocol dispatch collaborators must share this pinned binding, even when
	// a caller supplied collaborators built from a normal catalog router.
	if componentRouter != nil {
		dispatchDeps.Lifecycle = guardDispatchLifecycle(componentRouter)
		dispatchDeps.Hydrator = pluginruntime.NewProtocolHydrator(componentRouter)
		dispatchDeps.KnowledgeSearch = pluginruntime.KnowledgeSearchFromResourceProvider(&plugin.ResourceRouterAdapter{Router: componentRouter})
		sessionBeginner = pluginruntime.NewProtocolWorkSessionBeginner(componentRouter)
		prereqPolicy = pluginruntime.NewProtocolPrerequisitePolicy(componentRouter)
	}

	leaseTiming, err := dispatch.ResolveAdhocLeaseTiming(nil)
	if err != nil {
		return DaemonBindings{}, err
	}
	allowCrossDirectory := true
	executionCapabilities := runcomposition.NewCapabilities(componentRouter)
	deps := mcp.DaemonToolDeps{
		GateContextValidator: executionCapabilities.GateContexts,
		Adhoc: &dispatch.AdhocDeps{RuntimeInputs: runtimeInputs, LeaseTiming: &leaseTiming, ExecutionSettingsVersion: coreexecutor.ExecutionSettingsVersion, Capabilities: executionCapabilities, EngineFactory: runcomposition.EngineFactoryFromRegistry(registry), TaskCall: taskcoord.Call(newDaemonInvoke(componentRouter)), TaskOwner: mode.Owner, ReferenceBootstrap: func(ctx context.Context, authority *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
			return authority.ReferenceBootstrapForKey(ctx, mode.Owner, "")
		}, OpenRecovery: OpenAdhocRecoverySession, AuthorityCall: func(authority *adhoclease.Store, call taskcoord.Call, sourceRoot string) taskcoord.Call {
			return taskcoord.Call(componentRouter.AdhocAuthorityCall(authority, sourceRoot, call))
		}},
		AllowCrossDirectory: &allowCrossDirectory,
		DispatchDeps:        &dispatchDeps,
		ProjectRoot:         projectRoot,
		RuntimeInputs:       runtimeInputs,
		WorkSessionBeginner: sessionBeginner,
		PrerequisitePolicy:  prereqPolicy,
		ValidateBindings:    check,
		AdmissionScope:      mode.Owner,
	}
	if componentRouter != nil {
		deps.Adhoc.GateAudit = daemonproto.GateAuditFor(componentRouter.Binding("daemon").Capabilities)
		for _, capability := range componentRouter.Binding("daemon").Capabilities {
			if capability.Name == daemonproto.CapabilityAdhocFix {
				deps.Adhoc.FixRounds = true
			}
			if capability.Name == daemonproto.CapabilityAdhocClaim {
				deps.Adhoc.ClaimReporting = true
			}
			if capability.Name == daemonproto.CapabilityRunContinuation {
				deps.Adhoc.Continuation = true
			}
		}
	}
	{
		binding := plugin.ComponentBinding{Component: "daemon"}
		var invoke func(context.Context, string, json.RawMessage) (json.RawMessage, error)
		if componentRouter != nil {
			binding = componentRouter.Binding("daemon")
			invoke = newDaemonInvoke(componentRouter)
		}
		deps.EnvironmentProblems = environmentreport.NewBindingReader(binding, projectRoot, check, invoke)
	}
	localSubscriber, err := taskevents.NewSocketSubscriber(projectRoot)
	if err != nil {
		slog.Warn("failed to initialize local task event subscriber", "project_root", projectRoot, "error", err)
	} else {
		deps.EventSubscriber = localSubscriber
	}
	// Bind the lister to projectRoot: `worker action=list view=execution` reports live worker
	// processes from the runtime registry and, separately, the executors this
	// project's daemon.yaml configures (re-read per call).
	localWorkerLister := mcp.NewLocalWorkerListerWithRoot(projectRoot, runtimeInputs)
	deps.WorkerLister = localWorkerLister
	// The notifier is attached UNCONDITIONALLY — outside the boot read below —
	// and decides on each terminal task event whether to raise a notification by
	// re-reading daemon.yaml through daemon.LoadConfig. A boot-time boolean gate
	// was wrong: an operator who enabled desktop notifications after the MCP
	// session started was never observed until a restart, and a daemon.yaml that
	// was merely unparseable at boot left a nil notifier forever. The re-read
	// happens once per terminal task event (bounded by task completions, not by
	// client requests) and LoadConfig only reads — it never creates a file — so
	// there is no per-request side effect and no reader-creates violation. No
	// cache: staleness isn't worth adding state with no measured need to serve.
	deps.DesktopNotifier = mcp.NewDesktopNotifierWithGate(func() (bool, error) {
		cfg, err := daemon.LoadConfig(projectRoot)
		if err != nil {
			return false, err
		}
		return cfg.Notifications.Desktop, nil
	})
	// allowCrossDirectory and ExecutionTimeout are re-read per dispatch, through
	// the same daemon.LoadConfig the notifier uses. A boot-time read froze them:
	// an operator who flipped the cross-directory permission or shortened the
	// timeout after the MCP session started was not observed until a restart, and
	// a daemon.yaml merely unparseable at boot silently left the permissive
	// cross-directory default in force. The source is called ONCE at the entry of
	// each enqueue/redispatch and returns an immutable snapshot, so an in-flight
	// dispatch never sees a mid-run edit and concurrent dispatches never share
	// mutable config. LoadConfig only reads — it never creates a file — and it runs
	// per dispatch (bounded by dispatches, not by client requests). When the
	// re-read fails the dispatch is REFUSED: inability to evaluate a permission is
	// not a pass, unlike the old fallback which allowed cross-directory.
	deps.DispatchConfigSource = buildDispatchConfigSource(projectRoot)
	// Wire the work-session beginner + prerequisite policy from the host.
	// primaryStore satisfies the generic WorkSessionBeginner interface via
	// its WorkSessionStore methods (Begin/End). The prerequisite-policy
	// closure comes out of SharedHandlerCollaborators alongside the other
	// lifecycle hooks (design, transition). Both dependencies are nil-safe — if
	// either piece is missing the daemon retains its default behavior.
	// TaskCreator is a DISPATCH essential (adhoc task creation), not a gate
	// collaborator: wire it on plugin-daemon reachability, not gate availability.
	// In cloud mode gatesDisabled=true but the router is present; the old guard
	// left TaskCreator nil and broke `tasks dispatch --prompt`. Mirrors the
	// hydrator/dispatchLifecycle wiring in app_services.go.
	if componentRouter != nil {
		deps.Placements = newNamedPlacements(componentRouter, projectRoot)
		deps.SourceRevision = gitSourceRevision
		deps.TaskCreator = pluginruntime.NewProtocolTaskCreator(componentRouter)
		// The status-to-start-state ask (ADR 0015) rides the same plugin-daemon
		// reachability contract. Nil when there is no router, which the tool
		// treats as "cannot ask" — distinct from a plugin-side missing method.
		// The daemon dispatch paths CONSUME it: both enqueue and redispatch
		// resolve their start state through applyPluginStartState, which asks
		// this resolver and fails closed on a decline, a missing method or a
		// reported process that disagrees with the one being enqueued.
		deps.ValidateTaskWorkflow = componentRouter.ValidateTaskWorkflow
		deps.WorkflowStartStateResolver = pluginruntime.NewProtocolWorkflowStartStateResolver(componentRouter)
	}
	if mode.LocalLifecycle && projectRoot != "" {
		// The daemon/escalation store is a bounded-context sibling of the
		// SDLC/project store. It is resolved off the PROJECT ROOT (not the
		// effective WEFT_DB dir) to stay byte-identical with the plugin-side
		// writer (workerEscalationCreator / bridge_daemon_lifecycle), which opens
		// <projectRoot>/.weft/daemon.db. Reading it from a WEFT_DB-relative dir
		// here would split the read path from the write path. Aligning both sides
		// on the WEFT_DB base dir is a separate plugin-side follow-up; until then
		// the shared storepaths.DaemonDBFileName constant keeps the filename in
		// one place. See docs/plugins/environment-and-transport.md.
		//
		// The provider is attached UNCONDITIONALLY, and opened on first use IF AND
		// ONLY IF the plugin-side writer has created the database — the host is the
		// READER of this store and never creates it. A boot-time os.Stat existence
		// gate was wrong: the plugin-side writer creates daemon.db only on the FIRST
		// escalation, so an MCP session that started before any escalation had no
		// provider at all and refused `daemon action=redispatch` ("escalation
		// provider not configured") even after the store came into existence in that
		// same session. The lazy store re-asks existence on every use through the
		// same daemonesc.NewStore opener the plugin-side writer uses, so the two
		// paths cannot diverge; when the file is absent both read paths answer with
		// an accurate empty result instead of creating WAL artifacts in the
		// operator's worktree.
		daemonDBPath := filepath.Join(projectRoot, storepaths.DirName, storepaths.DaemonDBFileName)
		deps.EscalationProvider = daemonEscalationProvider(daemonDBPath)
	}
	if mode.RemoteFleet || mode.RemoteLifecycle || (mode.Owner != "" && !mode.LocalLifecycle) {
		remote := mcp.NewProtocolEscalationProvider(newDaemonInvoke(componentRouter), projectRoot)
		deps.EscalationProvider = &guardedRemoteEscalations{guardedEscalations: &guardedEscalations{provider: remote, check: check}, remote: remote}
	}
	if deps.EscalationProvider != nil {
		if _, remote := deps.EscalationProvider.(dispatch.RemoteSettlementProvider); !remote {
			guarded := &guardedEscalations{provider: deps.EscalationProvider, check: check}
			if mode.Owner == "weft-local" && componentRouter != nil && componentRouter.HasDaemonProvider() {
				guarded.pending = newDaemonInvoke(componentRouter)
			}
			deps.EscalationProvider = guarded
		}
	}
	if componentRouter != nil && componentRouter.HasDaemonProvider() {
		deps.QueueReadHint = componentRouter.DaemonQueueReadHint()
		// Route enqueue over the daemon component (host -> stdio -> plugin).
		// BOTH daemon providers serve enqueue: the bundled weft-local plugin
		// (local SQLite queue) and the cloud SDLC plugin (C2 queue). See
		// docs/architecture/daemon-stdio-protocol.md.
		invoke := newDaemonInvoke(componentRouter)
		deps.DaemonInvoke = invoke
		pluginEnqueuer := mcp.NewProtocolEnqueuer(invoke, registry.RegisteredNames).
			WithExecutorInventory(registry.InventoryNames).
			WithProviderName(componentRouter.DaemonProviderName).
			WithPoolAdmissionCheck(mode.PoolAdmissionCheck).WithPoolOptionsResolver(mode.ResolvePoolOptions)
		if mode.RemoteEnqueue {
			deps.Enqueuer = pluginEnqueuer
		} else {
			deps.LocalEnqueuer = pluginEnqueuer
		}
		// Route costs_summary over the daemon component in BOTH modes. Unlike
		// metrics (C2-only, gated on remote fleet ownership below), costs_summary is served
		// by the bundled weft-local plugin (bridge_daemon_cost.go joins
		// cost_records to the local SDLC tables). Wiring it here (outside the
		// remote fleet ownership block) makes `daemon action=costs` work for local workers;
		// a cloud daemon provider that does not serve costs_summary surfaces a
		// clean METHOD_NOT_SUPPORTED rather than a crash.
		deps.CostsQuerier = mcp.NewProtocolCostsQuerier(invoke)
		// The task-consumer liveness read is wired on daemon-provider
		// reachability, like the enqueuer, because redispatch needs it in BOTH
		// modes: redispatch is refused unless a worker daemon is draining the
		// project's task queue, and the answer comes from the active daemon
		// component. Leaving it nil would make every redispatch refuse with
		// "no liveness client configured" — fail-closed, but useless. A provider
		// that does not serve worker_liveness surfaces an invoke error, which the
		// guard also treats as a refusal.
		deps.ConsumerLiveness = consumerliveness.NewProtocolClient(invoke, componentRouter.DaemonProviderName)
		// Fleet surfaces belong to this daemon owner, independently of storage.
		if mode.RemoteFleet {
			deps.StatusQuerier = mcp.NewProtocolTaskStatusQuerier(invoke)
			workerQuerier := mcp.NewProtocolWorkerQuerier(invoke)
			deps.WorkerLister = mcp.NewStrictCompositeWorkerLister(localWorkerLister, workerQuerier)
			deps.QueueAdmin = workerQuerier
			metricsQuerier := mcp.NewProtocolMetricsQuerier(invoke)
			deps.MetricsQuerier = metricsQuerier
			deps.ModelValidator = mcp.NewProtocolModelValidator(invoke)
			// Event streaming + patch download also route over the daemon
			// component (host -> stdio -> plugin -> C2), replacing the removed
			// no-provider HTTP fallback. The plugin owns the C2 endpoints, auth,
			// and tenant scoping; core only routes to neutral protocol clients.
			// The cloud event subscriber composes with the always-present local
			// socket subscriber so local lifecycle events keep flowing even if a
			// cloud poll transiently errors.
			if localSubscriber != nil {
				deps.EventSubscriber = mcp.NewCompositeEventSubscriber(localSubscriber, mcp.NewProtocolEventSubscriber(invoke))
			} else {
				deps.EventSubscriber = mcp.NewProtocolEventSubscriber(invoke)
			}
			deps.PatchDownloader = mcp.NewProtocolPatchDownloader(invoke)
		}
	}
	// Wire ProcessResolver so enqueue can resolve start/target states from
	// process definitions instead of hardcoding SDLC states.
	//
	// Use the bundled process provider (same as the CLI daemon path in
	// internal/cli/daemon_runtime.go). Loading workflows through a live
	// cloud transport can fail at startup in local mode, leaving the daemon
	// without a resolver — every workflow enqueue then returns
	// "process resolver not configured".
	//
	// Boot discovery excludes disabled plugins for both consumers.
	if providerErr != nil {
		slog.Warn("failed to discover bundled process provider for daemon", "error", providerErr)
	}
	if processResolver, err := process.NewProcessResolver(context.Background(), projectRoot, processProvider); err != nil {
		slog.Warn("failed to create process resolver for daemon", "error", err)
	} else {
		deps.ProcessResolver = processResolver
	}

	deps.WorkerLister = &guardedWorkerLister{lister: deps.WorkerLister, check: check}
	if deps.Enqueuer != nil {
		deps.Enqueuer = &guardedDaemonEnqueuer{enqueuer: deps.Enqueuer, check: check}
	}
	if deps.LocalEnqueuer != nil {
		deps.LocalEnqueuer = &guardedDaemonEnqueuer{enqueuer: deps.LocalEnqueuer, check: check}
	}
	if componentRouter != nil && componentRouter.HasWorkspaceProvider() {
		deps.WorkspaceUploader = &pluginUploaderAdapter{uploader: plugin.NewPluginWorkspaceUploader(componentRouter)}
	}
	return DaemonBindings{Deps: deps, Router: componentRouter, Mode: mode, LocalWorkerLister: localWorkerLister, LocalSubscriber: localSubscriber}, nil
}

// OpenAdhocRecoverySession shares the selected owner's recovery surface across
// standalone reads, dispatch replay and explicit binding recovery.
func OpenAdhocRecoverySession(ctx context.Context, source, owner string, inputs runtimepath.Inputs, issuer dispatch.RecoveryIssuer) (taskcoord.Call, func() error, error) {
	session, err := plugin.OpenAdhocRecoverySession(ctx, source, owner, inputs, issuer, func(root string, cfg *config.Config, selected []plugin.DiscoveredPlugin) coreplugin.ConfigSnapshot {
		return authconfig.BuildPluginConfigSnapshot(root, "", cfg, selected)
	})
	if err != nil {
		return nil, nil, err
	}
	return session.Call, session.Close, nil
}
