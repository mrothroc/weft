package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"

	coreexecutor "wefthq.dev/weft/core/executor"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"

	"wefthq.dev/weft/internal/storepaths"
)

// daemonSchedulerDiscoverEnabled is the discovery hook used by
// loadDaemonSchedulerPlugins. It is a package var (mirroring
// workerPluginDiscoverEnabled) so tests can inject synthetic plugin sets and
// exercise the source-precedence ownership resolution without spawning real
// subprocesses.
var daemonSchedulerDiscoverEnabled = plugin.DiscoverEnabled

// Worker runtime seams keep credential-boundary tests isolated from operator state.
var workerPluginDiscoverEnabled = plugin.DiscoverEnabled
var workerSelectCredentialBeforeSpawn = selectEffectiveWorkerCredentialBeforeSpawn

func init() {
	if DaemonRunner == nil {
		DaemonRunner = defaultDaemonRunner
	}
}

// A non-nil holder records constructor-supplied inputs; zero path values alone
// cannot distinguish an invocation snapshot from an omitted snapshot.
type capturedSchedulerInputs struct{ paths runtimepath.Inputs }

type preparedSchedulerRuntime struct {
	inputs                 *capturedSchedulerInputs
	manager                *plugin.PluginManager
	router                 *plugin.ComponentRouter
	root, storePath, owner string
	local                  bool
}

func newPreparedSchedulerRuntime(inputs runtimepath.Inputs) *preparedSchedulerRuntime {
	return &preparedSchedulerRuntime{inputs: &capturedSchedulerInputs{paths: inputs}}
}

type preparedSchedulerKey struct{}

// defaultDaemonRunner composes the DEFAULT (scheduler) daemon mode entirely from
// neutral, protocol-backed backends. It owns no SQLite store and no SDLC
// TaskService: every task-queue, scope, lifecycle, precondition, and gate
// operation routes to the active plugin's "daemon" component over the stdio
// protocol (the same no-privileged-plugin boundary established for worker mode).
// This file carries ZERO plugins/weft-local imports.
//
// Service owns admission; the worker owns execution, audit and finalization.

func defaultDaemonRunner(ctx context.Context, cfg *daemon.Config, projectRoot string, inputs runtimepath.Inputs) (err error) {
	ctx, finish, scopeErr := maintenance.StartHost(ctx, projectRoot, "scheduler", inputs)
	if scopeErr != nil {
		return scopeErr
	}
	defer finishMaintenanceScope(finish)

	prepared, ok := ctx.Value(preparedSchedulerKey{}).(*preparedSchedulerRuntime)
	if !ok || prepared == nil || prepared.router == nil {
		return fmt.Errorf("scheduler runtime requires admitted preparation")
	}
	root, err := storepaths.NormalizeStorePath(projectRoot)
	if err != nil || root != prepared.root {
		return fmt.Errorf("scheduler runtime preparation does not match project root")
	}
	router := prepared.router
	if !router.HasDaemonProvider() {
		return fmt.Errorf("no daemon plugin provider is active; scheduler requires a dispatch provider")
	}
	registry, err := buildWorkerRegistry(cfg, projectRoot, coreexecutor.VerbosityDefault)
	if err != nil {
		return err
	}
	resolved, err := config.Resolve(projectRoot)
	if err != nil {
		return err
	}
	disabled, err := plugin.ResolveDisabledSet(projectRoot, resolved.Config)
	if err != nil {
		return err
	}
	provider, providerErr := plugin.DiscoverBundledProcessProviderExcluding(projectRoot, disabled)
	bindings, err := app.ResolveDaemonBindings(projectRoot, registry, mcp.DispatchDeps{}, nil, nil, router, provider, providerErr, inputs)
	if err != nil {
		return err
	}
	if closer, ok := bindings.LocalSubscriber.(interface{ Close() error }); ok {
		defer func() { err = errors.Join(err, closer.Close()) }()
	}
	service := mcp.NewDaemonToolWithDeps(registry, bindings.Deps).ForegroundDispatchService(nil)
	backend := newPluginSchedulerBackend(router)
	runner, err := daemon.NewProducer(*cfg, daemon.ProducerDeps{Service: service, Backend: backend, Scope: backend})
	if err != nil {
		return fmt.Errorf("building scheduler producer: %w", err)
	}
	return runner.Run(ctx)
}

// loadDaemonSchedulerPlugins discovers, loads, and activates the plugin
// components the scheduler daemon routes over: the "daemon" component (task
// queue / scope / lifecycle) and the "gates" component (review/gate evaluation).
// It mirrors the worker-mode activation in loadWorkerPlugins so both
// daemon modes share the same protocol boundary. The returned ComponentRouter
// is the single dispatch handle for every neutral backend in this file.
//
// DiscoverEnabled includes the bundled daemon provider and refuses unreadable
// enablement policy. Load warnings remain non-fatal; the caller requires an
// active daemon provider.
// prepareSchedulerRuntime captures the existing loader's one selection. The
// loader remains the read-policy call site; its optional capture is reused by
// the admitted runtime instead of making another selection.
func prepareSchedulerRuntime(root string, inputs runtimepath.Inputs) (*preparedSchedulerRuntime, error) {
	prepared := newPreparedSchedulerRuntime(inputs)
	_, _, err := loadDaemonSchedulerPlugins(root, inputs, prepared)
	if err != nil {
		return nil, err
	}
	return prepared, nil
}

func loadDaemonSchedulerPlugins(root string, inputs runtimepath.Inputs, capture ...*preparedSchedulerRuntime) (*plugin.PluginManager, *plugin.ComponentRouter, error) {
	_, finish, scopeErr := maintenance.StartHost(context.Background(), root, "plugin-start", inputs)
	if scopeErr != nil {
		return nil, nil, scopeErr
	}
	defer finishMaintenanceScope(finish)

	canonical := len(capture) > 0
	apiURL := getAPIURL()
	pluginMgr := newDaemonLoaderPluginManager()

	discovered, discoverErr := daemonSchedulerDiscoverEnabled(root, nil)
	// snapshot drives both the plugin config env (WEFT_PLUGIN_CONFIG) and the
	// authoritative ownership reconcile below. It is well-defined even when
	// discovery fails / returns nothing (BuildPluginConfigSnapshot handles an
	// empty plugin set), so it is built at function scope.
	snapshot := authconfig.BuildPluginConfigSnapshot(root, apiURL, nil, discovered)
	if discoverErr != nil {
		_ = pluginMgr.Close()
		return nil, nil, discoverErr
	} else if len(discovered) > 0 {
		pluginEnv := map[string]string{"WEFT_PROJECT_ROOT": root}
		if apiURL != "" {
			pluginEnv["WEFT_API_URL"] = apiURL
		}
		// R4 7823 config-forward block (minimal, see hard-fence note): forward the
		// same WEFT_PLUGIN_CONFIG snapshot the app-startup path builds so daemon-mode
		// plugin subprocesses resolve the same config (auth URLs, export.enabled, review roots)
		// instead of falling back to in-process defaults. This is the daemon-mode
		// equivalent of internal/app.attachPluginEnv; it intentionally does not touch
		// dispatch Service composition.
		if snapshotJSON, err := json.Marshal(snapshot); err != nil {
			slog.Warn("daemon plugin config snapshot marshal failed", "error", err)
		} else {
			pluginEnv["WEFT_PLUGIN_CONFIG"] = string(snapshotJSON)
		}
		for i := range discovered {
			if discovered[i].Env == nil {
				discovered[i].Env = make(map[string]string)
			}
			for k, v := range pluginEnv {
				discovered[i].Env[k] = v
			}
		}
		var envErr error
		discovered, envErr = plugin.AttachWorkspaceEnvironment(discovered, root)
		if envErr != nil {
			_ = pluginMgr.Close()
			return nil, nil, envErr
		}
		if loadErr := pluginMgr.Load(discovered); loadErr != nil {
			slog.Warn("daemon plugin loading failed", "error", loadErr)
		} else {
			slog.Info("daemon plugins loaded", "count", len(discovered))
		}
	}

	selectedPath, local := daemonSelectedStore(pluginMgr, root)
	bindings := pluginMgr.ComponentBindings("daemon")
	owner := ""
	if len(bindings) > 0 {
		owner = bindings[0].Owner
	}
	if owner == "" {
		_ = pluginMgr.Close()
		return nil, nil, fmt.Errorf("scheduler requires a selected daemon provider")
	}
	if canonical {
		var err error
		root, err = storepaths.NormalizeStorePath(root)
		if err != nil {
			_ = pluginMgr.Close()
			return nil, nil, err
		}
		if local {
			selectedPath, err = storepaths.NormalizeStorePath(selectedPath)
			if err != nil {
				_ = pluginMgr.Close()
				return nil, nil, err
			}
		}
	}
	if local {
		policy, err := storepaths.EvaluateRead(selectedPath, root, os.Stat)
		var refusal *storepaths.ExpectedStoreRefusal
		if err != nil && !errors.As(err, &refusal) {
			_ = pluginMgr.Close()
			return nil, nil, err
		}
		plugin.ApplySelectedStoreReadPolicy(pluginMgr, policy, true)
	}

	// Resolve "daemon" component ownership through the authoritative
	// PluginManager.Reconcile so the ComponentRouter routes via the published
	// ownership map (project > user/installed > embedded > bundled) instead of
	// the legacy source-rank fallback scan. Reconcile activates the winning
	// provider, so the scheduler/lifecycle backends can route
	// scheduler_* / task_* / work_session_* over the stdio protocol. This
	// mirrors the app-boot ownership resolution (internal/app.bootStdioPlugins)
	// and replaces the prior PreferredLoadedPluginForComponent + manual Activate
	// path that left pm.ownership empty.
	if _, fatal := reconcileDaemonPluginOwners(pluginMgr, snapshot, "scheduler startup"); fatal != nil {
		// The caller takes ownership only after successful loading.
		_ = pluginMgr.Close()
		return nil, nil, fatal
	}
	// Activate the "gates" component so the Orchestrator's gate router has a
	// review provider (ProcessGateRouter.HasReviewProvider()).
	activateGatePlugin(pluginMgr)

	router, bindingErr := app.ResolveDaemonRouting(plugin.NewComponentRouter(pluginMgr))
	if bindingErr != nil {
		_ = pluginMgr.Close()
		return nil, nil, bindingErr
	}
	if router.Binding("daemon").Owner != owner {
		_ = pluginMgr.Close()
		return nil, nil, fmt.Errorf("scheduler provider changed during preparation")
	}
	if len(capture) > 0 {
		prepared := newPreparedSchedulerRuntime(inputs)
		prepared.manager, prepared.router = pluginMgr, router
		prepared.root, prepared.storePath, prepared.owner = root, selectedPath, owner
		prepared.local = local
		*capture[0] = *prepared
	}
	return pluginMgr, router, nil
}
