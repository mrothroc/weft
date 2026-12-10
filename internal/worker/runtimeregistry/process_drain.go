package runtimeregistry

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"wefthq.dev/weft/internal/redaction"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/procidentity"
)

// RecordProcessDrain updates only the current identity under the same writer
// lock as lease-loss publication, retaining the other diagnostic atomically.
func (r *Registry) RecordProcessDrain(identity Entry, status public.WorkerProcessDrainStatus) error {
	matcher, err := r.generatedMatcher(identity.WorkerID)
	if err != nil {
		return err
	}
	// Keep the bounded original-field check before semantic decoding's JSON
	// allocation too: escaping must not hide a configured literal.
	if err := redaction.ValidateMetadata(matcher, status); err != nil {
		return err
	}
	raw, err := json.Marshal(status)
	if err != nil {
		return err
	}
	status, err = public.DecodeWorkerProcessDrainStatus(raw)
	if err != nil {
		return err
	}
	if status.State != "legacy_unproven_settle" {
		return errors.New("runtime marker is not a provider hold")
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	current, err := r.Read(identity.WorkerID)
	if err != nil {
		return err
	}
	if current.PID != identity.PID || !(procidentity.Identity{StartedAt: current.StartedAt, Exe: current.Exe}).Matches(procidentity.Identity{StartedAt: identity.StartedAt, Exe: identity.Exe}) || filepath.Clean(current.ProjectRoot) != filepath.Clean(identity.ProjectRoot) {
		return errors.New("runtime process identity changed")
	}
	if old := current.LastProcessDrain; old != nil && !status.ObservedAt.After(old.ObservedAt) {
		return nil
	}
	current.LastProcessDrain = &status
	if err := redaction.ValidateMetadata(matcher, current); err != nil {
		return err
	}
	raw, err = json.MarshalIndent(current, "", "  ")
	if err != nil {
		return err
	}
	return r.atomicWrite(r.entryPath(identity.WorkerID), raw, matcher)
}
