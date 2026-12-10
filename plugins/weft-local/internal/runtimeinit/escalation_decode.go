package runtimeinit

import (
	"encoding/json"

	plugingates "wefthq.dev/weft/plugins/weft-local/internal/gates"
)

func decodeEscalationResolutionInput(rawInput json.RawMessage) (plugingates.EscalationResolutionInput, error) {
	type inputJSON struct {
		EscalationID     string `json:"escalation_id"`
		ResolutionText   string `json:"resolution_text"`
		ResolutionOption *int   `json:"resolution_option"`
		ResolvedBy       string `json:"resolved_by"`
	}

	var decoded inputJSON
	if err := json.Unmarshal(rawInput, &decoded); err != nil {
		return plugingates.EscalationResolutionInput{}, err
	}

	input := plugingates.EscalationResolutionInput{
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
