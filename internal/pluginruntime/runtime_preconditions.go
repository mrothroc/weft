package pluginruntime

import (
	"fmt"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

// PreconditionRegistryInitializer registers plugin-owned transition
// preconditions into the host process registry.
type PreconditionRegistryInitializer func(registry *process.PreconditionRegistry, cfg PreconditionConfig) error

// PreconditionConfig carries an opaque, plugin-owned dependency handle for
// precondition closures. The host hands a Provider value (typically the
// primary store or another neutral handle) to the plugin initializer; the
// plugin is responsible for asserting it to whatever concrete interfaces its
// precondition closures need.
//
// Provider is intentionally typed as `any`: the process layer never sees
// domain-specific shapes, and the host stays free of plugin-internal store
// types. An earlier refactor replaced the SDLC-named `Stores process.PreconditionStores`
// bag with this neutral handle so the cloud plugin (and any future plugin)
// can supply equivalent lookups without host model imports.
type PreconditionConfig struct {
	Provider any
}

var preconditionRegistryInitializers = map[string]PreconditionRegistryInitializer{}

// RegisterPreconditionRegistryInitializer registers a plugin-owned
// precondition registry initializer by plugin name.
func RegisterPreconditionRegistryInitializer(pluginName string, initializer PreconditionRegistryInitializer) {
	if pluginName == "" || initializer == nil {
		return
	}
	preconditionRegistryInitializers[pluginName] = initializer
}

// InitRuntimePreconditions registers precondition implementations from the
// plugin that owns all required components.
func InitRuntimePreconditions(pm *plugin.PluginManager, disabled map[string]struct{}, requiredComponents []string, registry *process.PreconditionRegistry, cfg PreconditionConfig) error {
	if pm == nil || registry == nil {
		return nil
	}

	owner := EligibleOwner(pm, disabled, requiredComponents)
	if owner == "" {
		return nil
	}

	initializer, ok := preconditionRegistryInitializers[owner]
	if !ok {
		return nil
	}
	if err := initializer(registry, cfg); err != nil {
		return fmt.Errorf("init runtime preconditions for %q: %w", owner, err)
	}
	return nil
}
