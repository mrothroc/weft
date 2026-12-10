package app

import (
	"context"
	"fmt"
	"wefthq.dev/weft/internal/plugin"
)

type coreReadBootKey struct{}

// WithCoreReadBoot permits a host read to boot without a selected storage owner.
func WithCoreReadBoot(ctx context.Context) context.Context {
	return context.WithValue(ctx, coreReadBootKey{}, true)
}

// A core host may omit storage only when no enabled declarer or
// selected owner exists. An inactive selection is never absence.
func ensureHostStorage(router *plugin.ComponentRouter, pm *plugin.PluginManager, allowAbsent bool, disabled map[string]struct{}) error {
	if router == nil || pm == nil {
		return fmt.Errorf("storage capability check requires a plugin router and manager")
	}
	if router.HasStorageProvider() {
		return nil
	}
	// Preserve the pre-existing boot policy: aggregate startup failures only
	// when storage is required but unavailable, not for unrelated components.
	missingRequiredStorage := func() error {
		err := ensureStorageProvider(router)
		if startupErr := collectPluginStartupFailures(pm.AllPlugins()); startupErr != nil {
			return fmt.Errorf("%v: %w", err, startupErr)
		}
		return err
	}
	if _, selected := pm.OwnerForComponent("storage"); selected {
		return missingRequiredStorage()
	}
	for _, mp := range pm.AllPlugins() {
		if mp == nil || mp.Discovered.Manifest == nil {
			continue
		}
		m := mp.Discovered.Manifest
		if _, off := disabled[m.Name]; off {
			continue
		}
		if c := m.Components.Get("storage"); c != nil && c.Enabled {
			return missingRequiredStorage()
		}
	}
	if !allowAbsent {
		return missingRequiredStorage()
	}
	return nil
}

func activeVocabularyConsumers(pm *plugin.PluginManager) bool {
	if pm == nil {
		return false
	}
	for _, mp := range pm.ActivePlugins() {
		if mp == nil {
			continue
		}
		if m := mp.Discovered.Manifest; m != nil && m.Bundle != nil && len(m.Bundle.Tools) > 0 {
			return true
		}
	}
	return false
}

// PluginVocabulary supplies the active owner's metadata to MCP startup;
// bundled metadata is the existing fallback for older manifests.
func (a *App) PluginVocabulary() *plugin.PluginVocabularyMetadata {
	if a != nil && a.pluginManager != nil {
		if vocab := a.pluginManager.ActivePluginVocabulary(); vocab != nil {
			return vocab
		}
	}
	return plugin.BundledPluginVocabulary()
}

// HasStorageProvider exposes capability presence to the persistent MCP ingress.
func (a *App) HasStorageProvider() bool {
	return a != nil && a.componentRouter != nil && a.componentRouter.HasStorageProvider()
}
