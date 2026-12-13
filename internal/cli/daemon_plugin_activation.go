package cli

import (
	"errors"
	"log/slog"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

// reconcileDaemonPluginOwners shares daemon startup's refusal and warning policy.
// Callers retain cleanup and any use of the warning during credential derivation.
func reconcileDaemonPluginOwners(manager *plugin.PluginManager, snapshot coreplugin.ConfigSnapshot, surface string) (warning error, fatal error) {
	_, err := manager.Reconcile(snapshot)
	if err == nil {
		return nil, nil
	}
	var diagnostic *plugin.ReviewOwnerDeclaresNoGateTypesError
	if errors.As(err, &diagnostic) || errors.Is(err, plugin.ErrCapabilityConflict) {
		return nil, err
	}
	slog.Warn("plugin ownership reconcile failed", "surface", surface, "error", err)
	return err, nil
}
