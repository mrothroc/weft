package cli

import (
	"encoding/json"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
)

// dispatchGateRosterEntry is one gate that actually ran, with the recorded
// verdict when the runner evaluated that gate individually.
type dispatchGateRosterEntry struct {
	Name    string `json:"name"`
	Verdict string `json:"verdict,omitempty"`
}

// dispatchGateRosterSource mirrors the text renderer's provenance vocabulary:
// an empty value falls back to the observation's own shape so an older
// in-process observation never advertises an empty configured roster.
func dispatchGateRosterSource(obs *worker.RunObservation) string {
	if obs == nil {
		return ""
	}
	if source := obs.GateRosterSource; source != "" {
		return source
	}
	if obs.Mode == "no-workflow" {
		return "contract"
	}
	if len(obs.GateNames) > 0 {
		return "evaluations"
	}
	return "unobserved"
}

// dispatchGateRoster returns the actual roster named by the observation. The
// observation's gate names are the roster (a flat run names its bound contract
// gates there); verdicts are mapped from recorded gate_evaluation events by
// exact gate name. The flat runner records one aggregate evaluation over the
// whole bound set, so a name without an exact-match event keeps no verdict
// rather than inheriting a verdict it was never individually given.
func dispatchGateRoster(obs *worker.RunObservation) []dispatchGateRosterEntry {
	if obs == nil {
		return nil
	}
	verdicts := make(map[string]string, len(obs.GateNames))
	for _, receipt := range obs.Events {
		if receipt.Event == nil || receipt.Event.Kind != "gate_evaluation" {
			continue
		}
		var record executor.GateEvaluationRecord
		if json.Unmarshal(receipt.Event.Payload, &record) != nil || record.GateName == "" {
			continue
		}
		verdicts[record.GateName] = record.Outcome
	}
	entries := make([]dispatchGateRosterEntry, 0, len(obs.GateNames))
	for _, name := range obs.GateNames {
		entries = append(entries, dispatchGateRosterEntry{Name: name, Verdict: verdicts[name]})
	}
	return entries
}
