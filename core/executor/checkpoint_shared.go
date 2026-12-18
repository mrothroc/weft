package executor

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"

	"wefthq.dev/weft/core/gate"
)

const checkpointTTL = 24 * time.Hour

// MarshalStageOutputData serializes stage output for checkpoint persistence.
func MarshalStageOutputData(taskID string, data any) json.RawMessage {
	if data == nil {
		return nil
	}
	stageOutputJSON, err := json.Marshal(data)
	if err != nil {
		slog.Warn("checkpoint: failed to serialize stage output, saving without it",
			"task_id", taskID, "error", err)
		return nil
	}
	return stageOutputJSON
}

// GateCheckpointParams collects checkpoint fields common to runtime and worker paths.
type GateCheckpointParams struct {
	TaskID          string
	LeaseGeneration string
	LeaseToken      string
	ExecutionID     string
	WorkspacePath   string
	WorkspaceURI    string
	RequiredEngine  string
	Model           string
	PassedGates     []gate.GateResult
	StageOutputData any
	RetryCount      int
	GateNames       []string
	Invocations     []GateInvocation
	DisputeGuard    *GateDisputeGuard
}

// BuildGateCheckpoint creates a checkpoint with a fresh TTL.
func BuildGateCheckpoint(p GateCheckpointParams) GateCheckpoint {
	now := time.Now()
	return GateCheckpoint{
		CommandID:       newCheckpointCommandID(),
		Invocations:     cloneGateInvocations(p.Invocations),
		DisputeGuard:    cloneGateDisputeGuard(p.DisputeGuard),
		TaskID:          p.TaskID,
		LeaseToken:      p.LeaseToken,
		LeaseGeneration: p.LeaseGeneration,
		ExecutionID:     p.ExecutionID,
		WorkspacePath:   p.WorkspacePath,
		WorkspaceURI:    p.WorkspaceURI,
		RequiredEngine:  p.RequiredEngine,
		Model:           p.Model,
		PassedGates:     p.PassedGates,
		StageOutput:     MarshalStageOutputData(p.TaskID, p.StageOutputData),
		RetryCount:      p.RetryCount,
		GateNames:       p.GateNames,
		CreatedAt:       now,
		ExpiresAt:       now.Add(checkpointTTL),
	}
}

// ReissueCheckpointCommand returns cp as a new save command. Every save of a
// changed, loaded or copied checkpoint goes through it: resending an old
// command id with different content is refused by a verifying store.
func ReissueCheckpointCommand(cp GateCheckpoint) GateCheckpoint {
	cp.CommandID = newCheckpointCommandID()
	return cp
}

func cloneGateDisputeGuard(guard *GateDisputeGuard) *GateDisputeGuard {
	if guard == nil {
		return nil
	}
	copy := *guard
	copy.Disputes = cloneGateDisputes(guard.Disputes)
	return &copy
}

func newCheckpointCommandID() string { return uuid.NewString() }

// SaveWorkspaceCheckpointMetered marks workspace recovery pending before saving
// through the shared metered helper. A failed save leaves recovery pending.
func SaveWorkspaceCheckpointMetered(ctx context.Context, store CheckpointStore, cp GateCheckpoint, recovery *WorkspaceRecoveryState) bool {
	recovery.CheckpointPending()
	return SaveCheckpointMetered(ctx, store, cp)
}

// SaveCheckpointMetered saves a checkpoint and increments metrics on success.
func SaveCheckpointMetered(ctx context.Context, store CheckpointStore, cp GateCheckpoint) bool {
	if store == nil || LeaseLossFromContext(ctx) != nil {
		return false
	}
	if strings.TrimSpace(cp.CommandID) == "" {
		slog.Error("checkpoint: refusing save without a command id", "task_id", cp.TaskID)
		return false
	}
	if err := store.SaveCheckpoint(ctx, cp); err != nil {
		slog.Warn("checkpoint: failed to save",
			"task_id", cp.TaskID, "error", err)
		return false
	}
	GlobalCheckpointMetrics.SaveTotal.Add(1)
	slog.Info("checkpoint saved",
		"task_id", cp.TaskID,
		"passed_gates", len(cp.PassedGates),
		"retry_count", cp.RetryCount)
	return true
}

// DeleteCheckpointMetered deletes a checkpoint and increments metrics on success.
func DeleteCheckpointMetered(ctx context.Context, store CheckpointStore, taskID string) bool {
	if store == nil || LeaseLossFromContext(ctx) != nil {
		return false
	}
	if err := store.DeleteCheckpoint(ctx, taskID); err != nil && !checkpointAbsentOnly(err) {
		slog.Warn("checkpoint: failed to delete",
			"task_id", taskID, "error", err)
		return false
	}
	GlobalCheckpointMetrics.DeleteTotal.Add(1)
	slog.Info("checkpoint deleted",
		"task_id", taskID)
	return true
}

// EngineModelMetadata returns the escalation metadata keys that record which
// engine and model produced the escalated run. `engine` is always present (a
// worker cannot run without one); `model` is omitted when the run carried no
// model. Every escalation constructor — the runtime's own event, the workflow
// funnel, and the checkpoint-resume paths that only have a GateCheckpoint —
// uses this ONE helper so the two keys never drift apart.
func EngineModelMetadata(engine, model string) map[string]string {
	metadata := map[string]string{"engine": engine}
	if model != "" {
		metadata["model"] = model
	}
	return metadata
}
