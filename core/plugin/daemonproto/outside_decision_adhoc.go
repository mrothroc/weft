package daemonproto

import "encoding/json"

func outsideAdhocPayloadMatches(p OutsideDecisionPublishParams) bool {
	command, err := DecodeTaskAdhocCommand(p.Authority.Adhoc.Effect.Operation.Command)
	if err != nil || command.Event == nil {
		return false
	}
	raw, err := json.Marshal(command.Event)
	if err != nil {
		return false
	}
	a, e1 := DispatchRequestDigest(raw)
	b, e2 := DispatchRequestDigest(p.Payload)
	if e1 != nil || e2 != nil || a != b {
		return false
	}
	// These immutable correlations are frozen before the existing effect is signed.
	var obj struct {
		Metadata map[string]string `json:"metadata"`
	}
	if json.Unmarshal(p.Payload, &obj) != nil {
		return false
	}
	return obj.Metadata["outside_decision_outcome_id"] == p.OutcomeID && obj.Metadata["outside_decision_selected_event_id"] == p.SelectedEventID
}
