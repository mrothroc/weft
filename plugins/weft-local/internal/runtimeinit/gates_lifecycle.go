package runtimeinit

import (
	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/gateprovider"
	plugingates "wefthq.dev/weft/plugins/weft-local/internal/gates"
)

func initRuntimeGates(registry *process.GateRegistry, processName string) error {
	if err := (gateprovider.SDLCGateProvider{}).RegisterProcessGates(registry, processName); err != nil {
		return err
	}
	registry.RegisterGates("design", "design-lifecycle", designLifecycleGates())
	registry.RegisterGates("release", "release-lifecycle", releaseLifecycleGates())
	registry.RegisterGates("escalation", "escalation-lifecycle", escalationLifecycleGates())

	return nil
}

func releaseLifecycleGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"release_shipped": process.CoreJSONGateFactory(process.CoreJSONGateSpec[plugingates.ReleaseDeployInput]{
			Name: "release_shipped",
			New:  func() coregate.Gate { return plugingates.NewReleaseShippedGate() },
		}),
	}
}

func designLifecycleGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"design_review_clean": process.CoreJSONGateFactory(process.CoreJSONGateSpec[plugingates.DesignApprovalInput]{
			Name: "design_review_clean",
			New:  func() coregate.Gate { return plugingates.NewDesignReviewCleanGate() },
		}),
	}
}

func escalationLifecycleGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"escalation_resolution_complete": process.CoreJSONGateFactory(process.CoreJSONGateSpec[plugingates.EscalationResolutionInput]{
			Name:   "escalation_resolution_complete",
			New:    func() coregate.Gate { return plugingates.NewEscalationResolutionCompleteGate() },
			Decode: decodeEscalationResolutionInput,
		}),
	}
}
