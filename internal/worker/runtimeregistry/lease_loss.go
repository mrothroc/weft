package runtimeregistry

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"
	"wefthq.dev/weft/internal/redaction"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/procidentity"
)

// LeaseLossRecord is deliberately closed and never contains a bearer token.
type LeaseLossRecord struct {
	TaskID          string    `json:"task_id"`
	ExecutionID     string    `json:"execution_id"`
	LeaseID         string    `json:"lease_id"`
	LeaseGeneration string    `json:"lease_generation"`
	Reason          string    `json:"reason"`
	ObservedAt      time.Time `json:"observed_at"`
	CleanupState    string    `json:"cleanup_state"`
}

// RecordLeaseLoss updates under the registry lock only for this process identity.
func (r *Registry) RecordLeaseLoss(identity Entry, loss executor.LeaseLoss, cleanup string) error {
	matcher, err := r.generatedMatcher(identity.WorkerID)
	if err != nil {
		return err
	}
	// Check hostile original fields before MarshalIndent can duplicate a large field.
	candidate := LeaseLossRecord{TaskID: loss.TaskID, ExecutionID: loss.ExecutionID, LeaseID: worker.LeaseID(loss.Lease), LeaseGeneration: loss.Lease.Generation, Reason: string(loss.Reason), ObservedAt: loss.ObservedAt, CleanupState: cleanup}
	if err := redaction.ValidateMetadata(matcher, candidate); err != nil {
		return err
	}

	if loss.ObservedAt.IsZero() {
		loss.ObservedAt = time.Now().UTC()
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
		return fmt.Errorf("runtime worker identity changed")
	}
	old := current.LastLeaseLoss
	leaseID := worker.LeaseID(loss.Lease)
	if old != nil && old.ExecutionID == loss.ExecutionID {
		if old.TaskID != loss.TaskID || old.LeaseID != leaseID || old.LeaseGeneration != loss.Lease.Generation || old.Reason != string(loss.Reason) {
			return fmt.Errorf("lease loss identity changed for execution %q", loss.ExecutionID)
		}
		if old.CleanupState == "confirmed" && cleanup != "confirmed" {
			return nil
		}
		// Cleanup advances this event without changing its identity or observation.
		old.CleanupState = cleanup
	} else {
		if old != nil && !loss.ObservedAt.After(old.ObservedAt) {
			return nil
		}
		current.LastLeaseLoss = &LeaseLossRecord{TaskID: loss.TaskID, ExecutionID: loss.ExecutionID, LeaseID: leaseID, LeaseGeneration: loss.Lease.Generation, Reason: string(loss.Reason), ObservedAt: loss.ObservedAt, CleanupState: cleanup}
	}
	if err := redaction.ValidateMetadata(matcher, current); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return err
	}
	return r.atomicWrite(r.entryPath(identity.WorkerID), raw, matcher)
}
