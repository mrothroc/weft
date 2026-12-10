package weftlocal

import (
	"encoding/json"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/process"
	plugin_gates "wefthq.dev/weft/plugins/weft-local/internal/gates"
)

// ReleaseGates exposes weft-local's release lifecycle gates through the
// process registry. The registry's canonical contract is core/gate.Gate; this
// JSON factory is only the MCP boundary adapter.
//
// CoreJSONGateSpec no longer carries Category / Dimensions / Threshold.
// Scoring lives in the plugin-side review DTO the consumer decodes from
// coreresult.Result.Details. The release lifecycle gate is
// gate-pass-or-fail (no weighted scoring), so no client-side scoring
// conversion is needed.
func ReleaseGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"release_shipped": process.CoreJSONGateFactory(process.CoreJSONGateSpec[plugin_gates.ReleaseDeployInput]{
			Name: "release_shipped",
			New:  func() coregate.Gate { return plugin_gates.NewReleaseShippedGate() },
		}),
	}
}

// DesignGates exposes weft-local's design lifecycle gates through the process
// registry. Typed Go callers use the same core gate directly; JSON requests are
// decoded by this adapter before the gate runs.
func DesignGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"design_review_clean": process.CoreJSONGateFactory(process.CoreJSONGateSpec[plugin_gates.DesignApprovalInput]{
			Name: "design_review_clean",
			New:  func() coregate.Gate { return plugin_gates.NewDesignReviewCleanGate() },
		}),
	}
}

// EscalationGates exposes weft-local's escalation lifecycle gates through the
// process registry.
func EscalationGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"escalation_resolution_complete": process.CoreJSONGateFactory(process.CoreJSONGateSpec[plugin_gates.EscalationResolutionInput]{
			Name:   "escalation_resolution_complete",
			New:    func() coregate.Gate { return plugin_gates.NewEscalationResolutionCompleteGate() },
			Decode: decodeEscalationResolutionInput,
		}),
	}
}

func decodeEscalationResolutionInput(rawInput json.RawMessage) (plugin_gates.EscalationResolutionInput, error) {
	type escalationResolutionInputJSON struct {
		EscalationID     string `json:"escalation_id"`
		ResolutionText   string `json:"resolution_text"`
		ResolutionOption *int   `json:"resolution_option"`
		ResolvedBy       string `json:"resolved_by"`
	}

	var decoded escalationResolutionInputJSON
	if err := json.Unmarshal(rawInput, &decoded); err != nil {
		return plugin_gates.EscalationResolutionInput{}, err
	}

	input := plugin_gates.EscalationResolutionInput{
		EscalationID:   decoded.EscalationID,
		ResolutionText: decoded.ResolutionText,
		ResolvedBy:     decoded.ResolvedBy,
	}
	if decoded.ResolutionOption == nil {
		input.ResolutionOption = -1
	} else {
		input.ResolutionOption = *decoded.ResolutionOption
	}
	return input, nil
}
