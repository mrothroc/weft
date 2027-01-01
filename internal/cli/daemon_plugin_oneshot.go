package cli

import (
	"fmt"
	"log/slog"
	"os"

	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/plugin"
)

// newOneShotDaemonRouter is a package var so the host operator-stdio route
// functions (daemon_worker_operator.go) can be exercised end-to-end in tests
// against a fake daemon plugin transport, instead of stubbing the operator*
// function vars. Production wiring is newOneShotDaemonRouterImpl; tests swap
// this to return a *plugin.ComponentRouter backed by an InsertTestPlugin daemon
// provider whose Transport captures the method+params actually routed.
var newOneShotDaemonRouter = newOneShotDaemonRouterImpl

// Loader tests supply an active manager and exercise failures at the
// one-shot router's working directory lookup.
var (
	newDaemonLoaderPluginManager = plugin.NewPluginManager
	oneShotWorkingDirectory      = os.Getwd
)

func newOneShotDaemonRouterImpl(root, logName, routeName string) (*plugin.ComponentRouter, func(), error) {
	if err := requireProjectRoot(root); err != nil {
		return nil, nil, err
	}
	selected := selectedStoreForRoot(root)
	refusalRead := routeName == coreproto.MethodDispatchRefusalRead
	readOnly := refusalRead || routeName == daemonproto.MethodWorkerList || routeName == daemonproto.MethodWorkerLiveness || routeName == coreproto.MethodEnvironmentProblems
	var admission plugin.SelectedStoreReadAdmission
	if readOnly {
		var err error
		admission, err = plugin.PrepareSelectedStoreReadPolicy(root, selected, "daemon", nil)
		if err != nil {
			return nil, nil, err
		}
	}
	_, finish, err := maintenance.StartHost(commandContext(), root, "plugin-start")
	if err != nil {
		return nil, nil, err
	}
	apiURL := getAPIURL()
	pluginMgr := newDaemonLoaderPluginManager()
	cleanup := func() {
		_ = pluginMgr.Close()
		finishMaintenanceScope(finish)
	}
	succeeded := false
	defer func() {
		if !succeeded {
			cleanup()
		}
	}()

	discovered, discoverErr := plugin.DiscoverEnabled(root, nil)
	if discoverErr != nil {
		return nil, nil, discoverErr
	}
	snapshot := authconfig.BuildPluginConfigSnapshot(root, apiURL, nil, discovered)
	if len(discovered) > 0 {
		var envErr error
		discovered, envErr = plugin.AttachPluginEnvironment(discovered, selected, root, snapshot)
		if envErr != nil {
			return nil, nil, fmt.Errorf("daemon %s plugin environment: %w", logName, envErr)
		}
		// Refusal evidence belongs to the explicitly selected journal root.
		// Other one-shot operators use the invoking shell's workspace.
		directory := root
		if !refusalRead {
			var cwdErr error
			directory, cwdErr = oneShotWorkingDirectory()
			if cwdErr != nil {
				return nil, nil, cwdErr
			}
		}
		discovered, envErr = plugin.AttachWorkspaceEnvironment(discovered, directory)
		if envErr != nil {
			return nil, nil, envErr
		}
		if loadErr := pluginMgr.Load(discovered); loadErr != nil {
			slog.Warn(fmt.Sprintf("daemon %s plugin loading failed", logName), "error", loadErr)
		} else {
			slog.Info(fmt.Sprintf("daemon %s plugins loaded", logName), "count", len(discovered))
		}
	}
	if readOnly {
		if _, err := admission.Apply(pluginMgr); err != nil {
			return nil, nil, err
		}
	}

	if _, fatal := reconcileDaemonPluginOwners(pluginMgr, snapshot, logName); fatal != nil {
		return nil, nil, fatal
	}

	router, bindingErr := app.ResolveDaemonRouting(plugin.NewComponentRouter(pluginMgr))
	if bindingErr != nil {
		return nil, nil, bindingErr
	}
	if !router.HasDaemonProvider() {
		return nil, nil, fmt.Errorf("no daemon plugin provider is active; cannot route %s", routeName)
	}
	succeeded = true
	return router, cleanup, nil
}
