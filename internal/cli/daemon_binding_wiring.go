package cli

import (
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

// These call-site adapters use only the daemon binding API, never App boot,
// auth/session construction, or storage initialization in worker execution.
func resolveWorkerDaemonOwner(router *plugin.ComponentRouter, root string) (app.DaemonOwnerMode, error) {
	return app.ResolveDaemonOwner(router, root)
}
func trustedWorkerDaemonOperatorSource(source, dir, kind, root string) bool {
	return app.TrustedDaemonOperatorSource(source, dir, kind, root)
}
func workerPluginDirIsWithinProjectPluginsDir(dir, root string) bool {
	return app.PluginDirIsWithinProjectPluginsDir(dir, root)
}

// workerDaemonRouter reuses the loader's one daemon binding scope.
func workerDaemonRouter(manager *plugin.PluginManager) *plugin.ComponentRouter {
	if manager == nil {
		return nil
	}
	router, err := app.ResolveDaemonRouting(plugin.NewComponentRouter(manager))
	if router != nil || err == nil {
		return router
	}
	return plugin.NewPinnedComponentRouter(plugin.NewComponentRouter(manager), manager.ComponentBindings("daemon"), func(string) error { return err })
}

func remoteWorkerDaemonOperatorDeclared(declarations []plugin.CapabilityDecl) bool {
	return app.RemoteDaemonOperatorDeclared(declarations)
}
