package daemonproto

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
)

// MaintenanceRequestDigest excludes only current bearer-free epoch fencing and
// read selectors. Resume's comparison epoch remains a semantic command input.
// Owner payload bytes are represented by their validated original-byte digest.
func MaintenanceRequestDigest(method string, p MaintenanceRequest) (string, error) {
	if _, e := EncodeMaintenanceParams(method, p); e != nil {
		return "", e
	}
	inputDigest, commandDigest, mode, expected := "", "", p.Mode, ""
	if method == MethodMaintenanceSessionBegin || method == MethodMaintenanceSessionState && p.Prepare {
		b, e := json.Marshal(map[string]any{"sources": p.Sources, "targets": p.Targets})
		if e != nil {
			return "", e
		}
		inputDigest, e = DispatchRequestDigest(b)
		if e != nil {
			return "", e
		}
	}
	if method == MethodMaintenanceProgress && p.Mode == "prepare" {
		b, e := json.Marshal(map[string]any{"inputs": p.Inputs})
		if e != nil {
			return "", e
		}
		inputDigest, e = DispatchRequestDigest(b)
		if e != nil {
			return "", e
		}
	}
	if method == MethodMaintenanceProgress && p.Mode == "apply" {
		commandDigest = p.Commands[0].Digest
	}
	if method == MethodMaintenanceSessionState {
		if p.Prepare {
			mode = "prepare"
		} else {
			mode = "read"
		}
	}
	if method == MethodMaintenanceSessionResume {
		expected = p.Session.Epoch
	}
	b, e := json.Marshal(map[string]any{"version": p.Version, "method": method, "target": p.Session.Target, "plan": p.Session.Plan, "session_id": p.Session.SessionID, "principal_id": p.Session.PrincipalID, "operation_id": p.OperationID, "payload_format": p.Payload.Format, "payload_digest": p.Payload.Digest, "mode": mode, "input_digest": inputDigest, "command_digest": commandDigest, "resume_expected_epoch": expected})
	if e != nil {
		return "", e
	}
	return DispatchRequestDigest(b)
}

func maintenanceDigestWithout(value any, field string) (string, error) {
	raw, e := json.Marshal(value)
	if e != nil {
		return "", e
	}
	var object map[string]json.RawMessage
	if e = json.Unmarshal(raw, &object); e != nil {
		return "", e
	}
	delete(object, field)
	raw, e = json.Marshal(object)
	if e != nil {
		return "", e
	}
	return DispatchRequestDigest(raw)
}
func MaintenanceCheckpointDigest(p MaintenanceCheckpoint) (string, error) {
	return maintenanceDigestWithout(p, "digest")
}
func MaintenancePreparedCommandDigest(p MaintenanceCommand) (string, error) {
	return maintenanceDigestWithout(p, "digest")
}

// MaintenanceResultDigest binds the original operation facts. Current replay
// session epochs and current-head projections are independently fenced.
func MaintenanceResultDigest(method string, r MaintenanceResult) (string, error) {
	commands, artifacts, exports := []string{}, []string{}, []string{}
	before, after := []string{}, []string{}
	for _, v := range r.Commands {
		commands = append(commands, v.Digest)
	}
	for _, v := range r.Artifacts {
		artifacts = append(artifacts, v.ContentDigest)
	}
	for _, v := range r.Exports {
		exports = append(exports, v.DatasetDigest)
	}
	epoch := ""
	if len(r.Receipts) == 1 {
		epoch = r.Receipts[0].Epoch
		for _, v := range r.Receipts[0].BeforeCheckpoints {
			before = append(before, v.Digest)
		}
		for _, v := range r.Receipts[0].AfterCheckpoints {
			after = append(after, v.Digest)
		}
	}
	raw, e := json.Marshal(map[string]any{"version": r.Version, "method": method, "epoch": epoch, "payload_digest": r.Payload.Digest, "commands": commands, "required_sources": r.RequiredSources, "snapshot_required": r.SnapshotRequired, "before_checkpoints": before, "after_checkpoints": after, "artifacts": artifacts, "exports": exports})
	if e != nil {
		return "", e
	}
	return DispatchRequestDigest(raw)
}

// MaintenanceManifestDigest covers the complete neutral registry, including
// source-issued opaque request digests and prerequisite reports. Sorting copies
// makes identity independent of discovery order without altering caller data.
func MaintenanceManifestDigest(plan string, sources []MaintenanceSource, targets []MaintenanceTarget) (string, error) {
	if !maintenanceID(plan) || len(sources) == 0 || len(targets) == 0 {
		return "", Error("INVALID_PARAMS", "incomplete maintenance manifest")
	}
	sources = append([]MaintenanceSource{}, sources...)
	targets = append([]MaintenanceTarget{}, targets...)
	slices.SortFunc(sources, func(a, b MaintenanceSource) int { return strings.Compare(a.SourceID, b.SourceID) })
	slices.SortFunc(targets, func(a, b MaintenanceTarget) int {
		if a.OwnerID != b.OwnerID {
			return strings.Compare(a.OwnerID, b.OwnerID)
		}
		if a.StoreID != b.StoreID {
			return strings.Compare(a.StoreID, b.StoreID)
		}
		return strings.Compare(a.Root, b.Root)
	})
	for i, s := range sources {
		if !maintenanceValue(reflect.ValueOf(s)) || i > 0 && sources[i-1].SourceID == s.SourceID {
			return "", Error("INVALID_PARAMS", "invalid maintenance source registry")
		}
	}
	for i, t := range targets {
		if !maintenanceValue(reflect.ValueOf(t)) || i > 0 && targets[i-1] == t {
			return "", Error("INVALID_PARAMS", "invalid maintenance target registry")
		}
	}
	raw, e := json.Marshal(struct {
		Version int                 `json:"version"`
		PlanID  string              `json:"plan_id"`
		Targets []MaintenanceTarget `json:"targets"`
		Sources []MaintenanceSource `json:"sources"`
	}{1, plan, targets, sources})
	if e != nil {
		return "", e
	}
	return DispatchRequestDigest(raw)
}
