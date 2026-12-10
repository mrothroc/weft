package daemonproto

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
)

const CapabilityProcessDrainHold = "execution:process-drain-hold-v1"

const CapabilityProcessDrainNoEngineLaunch = "execution:process-drain-no-engine-launch-v1"

const (
	ProcessDrainWorkspaceLabel             = "process_drain_workspace"
	ProcessDrainWorkspacePersistentRoot    = "persistent_root"
	ProcessDrainWorkspaceLeaseIsolated     = "lease_isolated"
	ErrorKindProcessWorkspaceReuseUnproven = "process_workspace_reuse_unproven"
	ProcessWorkspaceReuseRemedy            = "select an existing isolated workspace policy and restart the worker; persistent reuse requires authorized complete census proof"
)

// ProcessDrain is trusted host evidence, never engine-provided output.
type ProcessDrain struct {
	State    string                     `json:"state"`
	Evidence []execproc.ProcessEvidence `json:"evidence"`
	Reason   string                     `json:"reason,omitempty"`
}

// WorkerProcessDrainStatus is a non-secret diagnostic projection. It grants no
// execution, cleanup or recovery authority.
type WorkerProcessDrainStatus struct {
	Recovery             *ProcessRecoveryRecord `json:"recovery,omitempty"`
	PendingCensusID      string                 `json:"pending_census_id,omitempty"`
	Provider             string                 `json:"provider"`
	TaskID               string                 `json:"task_id"`
	RunID                string                 `json:"run_id,omitempty"`
	ExecutionID          string                 `json:"execution_id,omitempty"`
	ExecutionCorrelation string                 `json:"execution_correlation,omitempty"`
	HoldID               string                 `json:"hold_id,omitempty"`
	HoldRevision         uint64                 `json:"hold_revision,omitempty"`
	EntryError           string                 `json:"entry_error,omitempty"`
	EntryIndex           *uint64                `json:"entry_index,omitempty"`
	LeaseID              string                 `json:"lease_id"`
	State                string                 `json:"state"`
	ObservedAt           time.Time              `json:"observed_at"`
	HeldAt               *time.Time             `json:"held_at,omitempty"`
	Drain                *ProcessDrain          `json:"drain,omitempty"`
}

func DecodeProcessDrain(raw json.RawMessage) (ProcessDrain, error) {
	return decodeProcessDrain(raw, false)
}

// DecodeWorkerFailProcessDrain also accepts the pre-invocation terminal proof.
func DecodeWorkerFailProcessDrain(raw json.RawMessage) (ProcessDrain, error) {
	return decodeProcessDrain(raw, true)
}

func decodeProcessDrain(raw json.RawMessage, workerFail bool) (ProcessDrain, error) {
	var d ProcessDrain
	if err := jsonstrict.Decode(raw, &d, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)); err != nil {
		return d, err
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || d.Evidence == nil || (d.State != "unknown" && d.State != "proven_drained") {
		return d, errors.New("invalid process drain aggregate")
	}
	if workerFail && d.Reason == executor.DrainReasonNoEngineLaunch {
		if d.State == "proven_drained" && len(d.Evidence) == 0 {
			return d, nil
		}
		return d, errors.New("invalid pre-launch process drain proof")
	}
	seen := map[string]bool{}
	for _, e := range d.Evidence {
		if d.State == "proven_drained" && (e.Nonce == "" || seen[e.Nonce]) {
			return d, errors.New("invalid process launch coverage")
		}
		seen[e.Nonce] = true
		if d.State == "proven_drained" {
			if !e.DrainKnown || (!e.Joined && !e.NotStarted) {
				return d, errors.New("process drain is unproven")
			}
			if e.NotStarted {
				if e.Joined || e.Leader.PID != 0 || len(e.Owned) != 0 {
					return d, errors.New("contradictory unstarted process evidence")
				}
			} else {
				if e.Leader.PID <= 0 || e.Leader.Group <= 0 || e.Leader.Birth == "" || e.Leader.Nonce != e.Nonce {
					return d, errors.New("missing process leader identity")
				}
				for _, p := range e.Owned {
					if p.PID != e.Leader.PID || p.Birth != e.Leader.Birth || p.Nonce != e.Nonce {
						return d, errors.New("unretired process descendant")
					}
				}
			}
		}
	}
	if d.State == "proven_drained" && (len(d.Evidence) == 0 || d.Reason != "") {
		return d, errors.New("missing complete process drain proof")
	}
	return d, nil
}

// DecodeWorkerProcessDrainStatus also validates HOST-normalized diagnostics.
// Provider response decoders must reject a provider-supplied invalid_entry.
func DecodeWorkerProcessDrainStatus(raw json.RawMessage) (WorkerProcessDrainStatus, error) {
	var s WorkerProcessDrainStatus
	fields, err := decodeProcessHoldObject(raw, &s, "provider", "task_id", "lease_id", "state", "observed_at")
	if err != nil {
		return s, err
	}
	if s.Provider == "" || s.ObservedAt.IsZero() {
		return s, errors.New("incomplete process drain status")
	}
	present := func(key string) bool { _, ok := fields[key]; return ok }
	if present("recovery") || present("pending_census_id") {
		if s.State != "held_unknown" || s.Recovery == nil {
			return s, errors.New("invalid recovery status branch")
		}
		recovery, err := DecodeProcessRecoveryRecord(fields["recovery"])
		if err != nil {
			return s, err
		}
		s.Recovery = &recovery
		if present("pending_census_id") && !processHoldOperationID(s.PendingCensusID) {
			return s, errors.New("invalid pending census identity")
		}
	}
	if s.State == "invalid_entry" {
		if s.TaskID != "" || s.LeaseID != "" || s.ExecutionCorrelation != "unavailable" ||
			s.EntryError != "invalid_process_drain_entry" || s.EntryIndex == nil ||
			present("hold_id") || present("hold_revision") || present("execution_id") || present("run_id") || present("held_at") || present("drain") {
			return s, errors.New("invalid host process-drain diagnostic")
		}
		return s, nil
	}
	if s.TaskID == "" || s.LeaseID == "" || s.Drain == nil || present("entry_error") || present("entry_index") {
		return s, errors.New("incomplete process drain status")
	}
	switch s.State {
	case "held_unknown":
		if s.HeldAt == nil || s.HeldAt.IsZero() || s.HoldID == "" || s.HoldRevision == 0 || s.HoldRevision > math.MaxInt64 {
			return s, errors.New("invalid process hold identity")
		}
		switch s.ExecutionCorrelation {
		case "available":
			if s.ExecutionID == "" {
				return s, errors.New("missing execution correlation")
			}
		case "unavailable":
			if present("execution_id") {
				return s, errors.New("contradictory execution correlation")
			}
		default:
			return s, errors.New("missing execution correlation")
		}
	case "legacy_unproven_settle":
		if s.ExecutionID == "" || present("execution_correlation") && s.ExecutionCorrelation != "available" || present("held_at") || present("hold_id") || present("hold_revision") {
			return s, errors.New("invalid legacy process-drain status")
		}
	default:
		return s, errors.New("invalid process drain status")
	}
	d, err := DecodeProcessDrain(fields["drain"])
	if err != nil || d.State != "unknown" {
		return s, errors.New("invalid retained process drain")
	}
	s.Drain = &d
	return s, nil
}
