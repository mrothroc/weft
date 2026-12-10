package pluginruntime

import (
	"fmt"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

// GateRegistryInitializer registers plugin-owned local gate implementations for
// a process into the host-owned registry.
type GateRegistryInitializer func(registry *process.GateRegistry, processName string) error

var gateRegistryInitializers = map[string]GateRegistryInitializer{}

// RegisterGateRegistryInitializer registers a plugin-owned gate registry
// initializer by plugin name.
func RegisterGateRegistryInitializer(pluginName string, initializer GateRegistryInitializer) {
	if pluginName == "" || initializer == nil {
		return
	}
	gateRegistryInitializers[pluginName] = initializer
}

// InitRuntimeGates registers local gate implementations from the plugin that
// owns ALL of the required components. Owner resolution uses
// OwnerForComponent first, then ActiveComps fallback.
func InitRuntimeGates(pm *plugin.PluginManager, disabled map[string]struct{}, requiredComponents []string, registry *process.GateRegistry, processName string) error {
	if pm == nil || registry == nil || processName == "" {
		return nil
	}

	owner := EligibleOwner(pm, disabled, requiredComponents)
	if owner == "" {
		return nil
	}

	initializer, ok := gateRegistryInitializers[owner]
	if !ok {
		return nil
	}
	if err := initializer(registry, processName); err != nil {
		return fmt.Errorf("init runtime gates for %q: %w", owner, err)
	}
	return nil
}
