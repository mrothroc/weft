package pluginserver

import (
	"wefthq.dev/weft/internal/plugin/initdiag"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// RegisterStdioHandlers wires the normal stdio server and returns the component
// names for its handshake. Registration constructs handlers without opening the
// plugin's lazy store. Keep this same path for enumerating the wire surface.
func RegisterStdioHandlers(registry *Registry, plugin *weftlocal.Plugin, trace *initdiag.Trace) ([]string, error) {
	register := func(phase string, fn func() []string) []string { end := trace.Begin(phase); defer end(); return fn() }
	registerFallible := func(phase string, fn func() ([]string, error)) ([]string, error) {
		end := trace.Begin(phase)
		defer end()
		return fn()
	}
	// Each Register* func returns the components it wired. MergeComponents
	// deduplicates and sorts so a component present in more than one bridge
	// (e.g. "daemon", served by both the tool bridge's enqueue handler and the
	// docs/skills/daemon-hook bridge) appears exactly once in the InitResponse.
	components := register("main.RegisterPluginHandlers", func() []string { return RegisterPluginHandlers(registry, plugin) })
	components = MergeComponents(components, register("main.RegisterGitLand", func() []string { return registerGitLand(registry, plugin) }))
	components = MergeComponents(components, register("main.RegisterGateHandlers", func() []string { return RegisterGateHandlers(registry, plugin) }))
	components = MergeComponents(components, register("main.RegisterWorkflowHandlers", func() []string { return RegisterWorkflowHandlers(registry, plugin) }))
	components = MergeComponents(components, register("main.RegisterDocsSkillsDaemonHandlers", func() []string { return RegisterDocsSkillsDaemonHandlers(registry) }))

	// mergeFallible folds a Register* function that may fail its boot-time
	// backend construction into the accumulated component set. The first such
	// failure aborts run() with a clear error so the plugin subprocess exits
	// cleanly (exit code 1) instead of unwinding a panic stack — registration
	// failures used to panic, which is hostile to debug from a stdio child.
	mergeFallible := func(reg []string, err error) error {
		if err != nil {
			return err
		}
		components = MergeComponents(components, reg)
		return nil
	}

	// Register storage protocol handlers so that the host's
	// StorageAdapter (component="storage") can route through this subprocess.
	// Previously these handlers ran in-process via the embedded transport;
	// now that the embedded boot path is removed they must be served by the
	// subprocess. The plugin's SQLite store is shared with the tool handlers
	// above, so all operations see the same database.
	if err := mergeFallible(registerFallible("main.RegisterStorageHandlers", func() ([]string, error) { return RegisterStorageHandlers(registry, plugin) })); err != nil {
		return nil, err
	}

	// Register the daemon worker_* protocol handlers so the host's
	// pluginWorkerBackend (the local, non-cloud daemon-plugin backend) can
	// lease/ack/progress/complete tasks from the plugin's own SQLite queue over
	// stdio. These extend the already
	// advertised "daemon" component (alongside daemon.enqueue). The host daemon
	// is wired to use this backend.
	components = MergeComponents(components, register("main.RegisterDaemonWorkerHandlers", func() []string { return RegisterDaemonWorkerHandlers(registry, plugin) }))

	// Register the protocol-backed task-completion lock
	// (daemon.lock / daemon.unlock) so the host's storeTaskLocker can
	// set/clear LockedBy over stdio instead of opening the plugin's SQLite
	// store in-process. This prevents executors from bypassing gate
	// evaluation via `weft tasks complete`. Extends the "daemon" component.
	if err := mergeFallible(registerFallible("main.RegisterDaemonLockHandlers", func() ([]string, error) { return RegisterDaemonLockHandlers(registry, plugin) })); err != nil {
		return nil, err
	}

	// Register local cost aggregation (daemon.costs_summary) so the MCP `daemon`
	// tool's `action=costs` routes SDLC-table joins through the plugin. (The
	// user-facing `weft daemon costs` CLI was retired with the daemon noun; the
	// surviving surface is the MCP daemon tool.)
	components = MergeComponents(components, register("main.RegisterDaemonCostHandlers", func() []string { return RegisterDaemonCostHandlers(registry, plugin) }))

	// Register the daemon retry-classification handlers
	// (daemon.retry_classify / daemon.retry_prompt) so the host worker's
	// neutral RetryPolicyProvider can classify gate violations into
	// AUTO_FIX/HUMAN_DECISION/ESCALATE over stdio instead of importing the
	// SDLC workflow package in-process. These extend the already advertised
	// "daemon" component.
	components = MergeComponents(components, register("main.RegisterDaemonRetryHandlers", func() []string { return RegisterDaemonRetryHandlers(registry, plugin) }))

	// Register the daemon prompt-context handlers
	// (daemon.prompt_extract / daemon.prompt_augment) so the host worker's
	// neutral PromptContextExtractor can read prompt fields from and inject the
	// augmented description into the opaque task spec over stdio, instead of
	// hardcoding the SDLC spec field layout in core/worker. These extend the
	// already advertised "daemon" component.
	components = MergeComponents(components, register("main.RegisterDaemonPromptHandlers", func() []string { return RegisterDaemonPromptHandlers(registry, plugin) }))

	// Register the daemon scheduler_* protocol handlers so the
	// host's neutral pluginSchedulerBackend (daemon.Queue + daemon.ScopeProvider)
	// can run dependency-aware frontier discovery + inline hydration over stdio
	// from the plugin's own SQLite store. These extend the already advertised
	// "daemon" component (alongside daemon.enqueue and the worker_* methods).
	// daemon_runtime.go's scheduler composition is wired to use this backend.
	if err := mergeFallible(registerFallible("main.RegisterDaemonSchedulerHandlers", func() ([]string, error) { return RegisterDaemonSchedulerHandlers(registry, plugin) })); err != nil {
		return nil, err
	}

	// Expose the gated-dispatch precondition surface
	// (scheduler_evaluate_transition) on the "daemon" component so the host
	// Orchestrator can evaluate store-backed preconditions out-of-process and
	// stay domain-neutral. daemon_runtime.go's Orchestrator is wired to a
	// neutral PreconditionRouter driven by this handler.
	if err := mergeFallible(registerFallible("main.RegisterDaemonDispatchHandlers", func() ([]string, error) { return RegisterDaemonDispatchHandlers(registry, plugin) })); err != nil {
		return nil, err
	}

	components = MergeComponents(components, register("main.RegisterTaskAdhocHandlers", func() []string { return RegisterTaskAdhocHandlers(registry, plugin) }))

	components = MergeComponents(components, register("main.RegisterPoolCoordination", func() []string { return registerPoolCoordination(registry, plugin, nil) }))

	// Expose the core pool worktree-clearance prefix (pool_worktree_clearance_begin/end)
	// so the host prune can hold an exclusion on a path while it checks
	// references and removes the tree. This extends the already advertised
	// "daemon" component next to pool coordination.
	components = MergeComponents(components, register("main.RegisterWorktreeClearance", func() []string { return registerWorktreeClearance(registry, plugin) }))

	// Expose the MCP daemon-dispatch surface used by the
	// host-process MCP DaemonTool (hydrate_task/task_get/task_project_process_name/
	// task_reopen_for_redispatch/task_restore_escalated/task_dispatch_config/
	// prerequisite_check). This lets enqueue/redispatch drain their remaining
	// in-process SDLC dispatch dependencies.
	if err := mergeFallible(registerFallible("main.RegisterDaemonDispatchMCPHandlers", func() ([]string, error) { return RegisterDaemonDispatchMCPHandlers(registry, plugin) })); err != nil {
		return nil, err
	}

	// Expose the task-id-keyed scheduler lifecycle surface
	// (task_release_claim/task_complete/task_fail/task_pause/task_log_progress/
	// task_create_escalation/task_list_timed_out/work_session_begin/
	// work_session_end) on the "daemon" component so the host's neutral
	// pluginLifecycleBackend can run the task-id-keyed DaemonDeps lifecycle deps
	// (Claimer.Release, TaskUpdater, EscalationCreator, TaskLister, Begin/End
	// work session) over stdio through the gate-enforcing TaskService. These are
	// distinct from the lease-token-keyed scheduler_* methods. daemon_runtime.go's
	// in-process lifecycle composition is wired to this backend.
	if err := mergeFallible(registerFallible("main.RegisterDaemonLifecycleHandlers", func() ([]string, error) { return RegisterDaemonLifecycleHandlers(registry, plugin) })); err != nil {
		return nil, err
	}

	return components, nil
}
