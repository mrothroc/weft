package admissionstore

import (
	"encoding/json"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/daemon/placement"
	"wefthq.dev/weft/internal/dispatchoptions"
)

type recoveryDisplay struct {
	Record           Record
	Submission       Submission
	WorkspaceState   string `json:"workspace_state,omitempty"`
	Plan             string
	Attempts         []SubmissionAttempt
	ProviderFence    *ProviderFenceView     `json:",omitempty"`
	ProviderEvidence []ProviderEvidenceView `json:",omitempty"`
}

func displayRecovery(view RecoveryView) recoveryDisplay {
	display := recoveryDisplay{
		Record: view.Record, Submission: view.Submission, WorkspaceState: view.WorkspaceState, Plan: view.Plan, Attempts: view.Attempts,
		ProviderFence: view.ProviderFence, ProviderEvidence: view.ProviderEvidence,
	}
	display.redact()
	return display
}

func publicRecoveryView(view RecoveryView) RecoveryView {
	display := displayRecovery(view)
	view.Record, view.Submission = display.Record, display.Submission
	return view
}

func redactHistoricalRecoveryDisplay(raw json.RawMessage) json.RawMessage {
	var snapshot recoveryDisplay
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return nil
	}
	snapshot.redact()
	clean, err := json.Marshal(snapshot)
	if err != nil {
		return nil
	}
	return clean
}

func (d *recoveryDisplay) redact() {
	if placement.Named(d.Record.Run.Placement) {
		// Named snapshots contain hydrated task input. The public view carries only
		// workspace state and correlation, without enqueue or artifact payloads.
		d.Record.FrozenRequest, d.Submission.Request, d.Submission.Named = nil, nil, nil
		return
	}
	d.Record.FrozenRequest = projectRecoveryRequest(d.Record.FrozenRequest, "Request", "contract")
	d.Submission.Request = projectRecoveryRequest(d.Submission.Request, "contract")
}

// projectRecoveryRequest removes the options member using the frozen and
// submitted request paths. Unprojectable request bodies are omitted.
func projectRecoveryRequest(raw json.RawMessage, path ...string) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	key := dispatchoptions.Field
	if len(path) > 0 {
		key = path[0]
	}
	fields, err := jsonstrict.Object(raw, []string{key}, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth))
	if err != nil {
		return nil
	}
	child, present := fields[key]
	if !present {
		return raw
	}
	if len(path) == 0 {
		delete(fields, key)
	} else {
		clean := projectRecoveryRequest(child, path[1:]...)
		if clean == nil {
			return nil
		}
		fields[key] = clean
	}
	clean, err := json.Marshal(fields)
	if err != nil {
		return nil
	}
	return clean
}
