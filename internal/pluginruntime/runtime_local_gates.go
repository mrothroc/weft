package pluginruntime

import (
	"context"
	"fmt"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/process"
)

// GateRouter is the generic gate-dispatch surface exposed to plugins that need
// to compose a local gate runner with an active remote gate provider.
type GateRouter interface {
	HasReviewProvider() bool
	EvaluateGate(ctx context.Context, req *process.GateRouteRequest) (*coreresult.Result, error)
}

// LocalGateConfig carries host-owned runtime dependencies needed to build a
// plugin-owned local gate runner.
type LocalGateConfig struct {
	ProjectRoot              string
	ProcessDefinition        *process.ProcessDefinition
	StochasticVerifierRouter GateRouter
}

// LocalGateInitializer returns the plugin-owned local gate function for the
// active process. Returning nil means the plugin has no local gates to add.
type LocalGateInitializer func(LocalGateConfig) (process.LocalGateFunc, error)

var localGateInitializers = map[string]LocalGateInitializer{}

// RegisterLocalGateInitializer registers a plugin-owned local gate initializer
// by plugin name.
func RegisterLocalGateInitializer(pluginName string, initializer LocalGateInitializer) {
	if pluginName == "" || initializer == nil {
		return
	}
	localGateInitializers[pluginName] = initializer
}

// InitLocalGateRunner initializes the local gate runner for the plugin that
// owns all required components. The host remains responsible for installing the
// returned function on its orchestrator.
func InitLocalGateRunner(pm *plugin.PluginManager, disabled map[string]struct{}, requiredComponents []string, cfg LocalGateConfig) (process.LocalGateFunc, error) {
	if pm == nil {
		return nil, nil
	}

	owner := EligibleOwner(pm, disabled, requiredComponents)
	if owner == "" {
		return nil, nil
	}

	initializer, ok := localGateInitializers[owner]
	if !ok {
		return nil, nil
	}
	fn, err := initializer(cfg)
	if err != nil {
		return nil, fmt.Errorf("init local gates for %q: %w", owner, err)
	}
	return fn, nil
}
