package daemonproto

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

const MethodWorkspaceRecoveryHolds = "workspace_recovery_holds"

// WorkspaceRecoveryHold is an operator observation of original custody.
type WorkspaceRecoveryHold struct {
	SourceRoot       string               `json:"source_root,omitempty"`
	RunID            string               `json:"run_id,omitempty"`
	TaskID           string               `json:"task_id,omitempty"`
	Attempt          *int64               `json:"attempt,omitempty"`
	LeaseGeneration  string               `json:"lease_generation,omitempty"`
	LeaseFingerprint string               `json:"lease_fingerprint,omitempty"`
	Reason           string               `json:"reason"`
	Host             *ProcessHostIdentity `json:"host,omitempty"`
	RuntimeLocator   string               `json:"runtime_locator,omitempty"`
}

type WorkspaceRecoveryHolds struct {
	Holds []WorkspaceRecoveryHold `json:"holds"`
}

func DecodeWorkspaceRecoveryHolds(raw json.RawMessage) (WorkspaceRecoveryHolds, error) {
	var wire struct {
		Holds []struct {
			WorkspaceRecoveryHold
			Task        json.RawMessage `json:"task_id"`
			Generation  json.RawMessage `json:"lease_generation"`
			Fingerprint json.RawMessage `json:"lease_fingerprint"`
			Attempt     json.RawMessage `json:"attempt"`
			Source      json.RawMessage `json:"source_root"`
			Locator     json.RawMessage `json:"runtime_locator"`
			Host        json.RawMessage `json:"host"`
		} `json:"holds"`
	}
	if err := DecodeClosed(raw, &wire); err != nil {
		return WorkspaceRecoveryHolds{}, err
	}
	if wire.Holds == nil {
		return WorkspaceRecoveryHolds{}, errors.New("missing workspace recovery holds")
	}
	result := WorkspaceRecoveryHolds{Holds: make([]WorkspaceRecoveryHold, 0, len(wire.Holds))}
	validID := func(id string) bool { return ValidLifecycleID(id) && !strings.ContainsRune(id, 0) }
	validTask := func(id string) bool { return id == "" || validID(id) }
	for _, row := range wire.Holds {
		hold := row.WorkspaceRecoveryHold
		// A hold without run correlation would silently miss the reclaim
		// matcher. An empty task identifier is valid for a taskless run.
		if !validID(hold.RunID) || !decodeOptionalHoldField(row.Task, &hold.TaskID, validTask) {
			return WorkspaceRecoveryHolds{}, errors.New("invalid workspace recovery hold identity")
		}
		if !ValidWorkspaceRecoveryReason(hold.Reason) {
			return WorkspaceRecoveryHolds{}, errors.New("invalid workspace recovery hold reason")
		}
		// Historical holds can lack provenance. Omitted fields express that gap.
		if !decodeOptionalHoldField(row.Generation, &hold.LeaseGeneration, ValidLifecycleGeneration) {
			return WorkspaceRecoveryHolds{}, errors.New("invalid workspace recovery lease generation")
		}
		if !decodeOptionalHoldField(row.Fingerprint, &hold.LeaseFingerprint, ValidLifecycleDigest) {
			return WorkspaceRecoveryHolds{}, errors.New("invalid workspace recovery lease fingerprint")
		}
		if row.Attempt != nil && (json.Unmarshal(row.Attempt, &hold.Attempt) != nil || hold.Attempt == nil || *hold.Attempt < 1) {
			return WorkspaceRecoveryHolds{}, errors.New("invalid workspace recovery attempt")
		}
		if !decodeOptionalHoldField(row.Source, &hold.SourceRoot, ValidWorkspaceRecoveryPath) {
			return WorkspaceRecoveryHolds{}, errors.New("invalid workspace recovery source root")
		}
		if !decodeOptionalHoldField(row.Locator, &hold.RuntimeLocator, ValidWorkspaceRecoveryPath) {
			return WorkspaceRecoveryHolds{}, errors.New("invalid workspace recovery runtime locator")
		}
		if row.Host != nil {
			host, err := DecodeProcessHostIdentity(row.Host)
			if err != nil {
				return WorkspaceRecoveryHolds{}, errors.New("invalid workspace recovery host identity")
			}
			hold.Host = &host
		}
		result.Holds = append(result.Holds, hold)
	}
	return result, nil
}

func decodeOptionalHoldField(raw json.RawMessage, field *string, valid func(string) bool) bool {
	if raw == nil {
		return true
	}
	var value *string
	if json.Unmarshal(raw, &value) != nil || value == nil || !valid(*value) {
		return false
	}
	*field = *value
	return true
}

var recoveryReasonCode = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

func ValidWorkspaceRecoveryReason(reason string) bool {
	return ValidLifecycleID(reason) && recoveryReasonCode.MatchString(reason)
}

// Check the spelling without opening an origin's potentially foreign path.
func ValidWorkspaceRecoveryPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsRune(path, 0)
}
