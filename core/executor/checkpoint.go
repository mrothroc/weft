package executor

import (
	"context"
	"encoding/json"
	"time"

	"wefthq.dev/weft/core/gate"
)

// GateCheckpoint captures the state of a gate pipeline evaluation so it can
// be resumed without re-running the executor. One checkpoint exists per task.
type GateCheckpoint struct {
	// CommandID identifies this save command. BuildGateCheckpoint mints one per
	// build, and a delivery retry resends the same value so a verifying store
	// replays its receipt. A changed checkpoint is a new command: derive it
	// with ReissueCheckpointCommand. It is never derived from content, because
	// re-saving earlier content after a later save would replay the earlier
	// receipt and skip the write.
	CommandID string `json:"command_id"`

	// Invocations are this run's gate invocations not yet acknowledged by the
	// store; see GateInvocationLedger.
	Invocations []GateInvocation `json:"gate_invocations,omitempty"`

	// DisputeGuard is set before a dispute-enabled rerun and cleared only
	// after the resulting adjudication audit is acknowledged. Startup holds an
	// outstanding guard for inspection instead of settling from saved state.
	DisputeGuard *GateDisputeGuard `json:"dispute_guard,omitempty"`

	// TaskID identifies the task whose gate pipeline is checkpointed.
	TaskID string `json:"task_id"`

	// LeaseToken is the active lease token for the task.
	LeaseToken      string `json:"lease_token"`
	LeaseGeneration string `json:"lease_generation"`

	// ExecutionID correlates this checkpoint with its originating execution;
	// it is not proof of lease ownership.
	ExecutionID string `json:"execution_id,omitempty"`

	// WorkspacePath is the filesystem path to the executor workspace,
	// allowing the worker to reconnect to an existing worktree on resume.
	WorkspacePath string `json:"workspace_path"`

	// RequiredEngine and Model record which engine and model produced the run
	// this checkpoint resumes. A worker that resumed and then had to escalate
	// (CHECKPOINT_EXPIRED/CORRUPTED, WORKSPACE_MISSING, RESUME_FAILED,
	// GATE_REJECTED_ON_RESUME) has no TaskLease to read them from — it only has
	// the checkpoint — so without these the escalation would carry no engine
	// and a redispatch would enqueue a row with an empty required engine. Both
	// are omitted when empty, so a checkpoint written by an older binary simply
	// reads back empty and the redispatch refuses it (fail closed).
	RequiredEngine string `json:"required_engine,omitempty"`
	Model          string `json:"model,omitempty"`

	// PassedGates holds the results of gates that passed or were not applicable.
	// On resume, only the remaining gates need to run.
	PassedGates []gate.GateResult `json:"passed_gates"`

	// StageOutput is the serialized output from the executor stage.
	// Stored as raw JSON because gate.StageOutput.Data is any (interface),
	// which cannot survive JSON round-trip without type information loss.
	// The consumer must unmarshal into the expected concrete type.
	StageOutput json.RawMessage `json:"stage_output"` // purity-allow:generic-gate-checkpoint-wire-field

	// WorkspaceURI is the durable-storage URI of the dehydrated workspace
	// tarball. Set when a worker dehydrates a workspace for checkpoint/resume.
	WorkspaceURI string `json:"workspace_uri,omitempty"`

	// RetryCount persists backoff state across restarts so the resumed
	// pipeline continues with the correct retry delay.
	RetryCount int `json:"retry_count"`

	// GateNames is the ordered list of gates that were being evaluated.
	// On resume, gates whose names appear in PassedGates are skipped.
	GateNames []string `json:"gate_names"`

	// CreatedAt records when the checkpoint was first saved.
	CreatedAt time.Time `json:"created_at"`

	// ExpiresAt enables cleanup of orphaned checkpoints from crashed workers.
	ExpiresAt time.Time `json:"expires_at"`
}

// WorkspaceDehydrator uploads a workspace directory to durable object storage
// and returns a URI that can be used to rehydrate the workspace later.
// Implementations are optional — nil means no workspace persistence.
// Workers backed by a persistent local filesystem typically do not set a
// dehydrator (gate state is sufficient because the filesystem survives
// restarts). Workers that do not share a persistent filesystem set an
// object-storage-backed dehydrator so workspace state survives process/host
// replacement.
type WorkspaceDehydrator interface {
	// Dehydrate creates a tarball of the workspace directory and uploads it
	// to durable storage. Returns an opaque storage URI.
	Dehydrate(ctx context.Context, taskID, workspacePath string) (workspaceURI string, err error)
}

// WorkspaceRehydrator downloads a workspace from durable storage and extracts
// it to a local directory. Returns the local filesystem path.
type WorkspaceRehydrator interface {
	// Rehydrate downloads and extracts a workspace from the given URI.
	// Returns the local path to the extracted workspace directory.
	Rehydrate(ctx context.Context, workspaceURI, taskID string) (localPath string, err error)
}

// CheckpointStore persists gate pipeline checkpoints for durable resume.
// Implementations must be safe for concurrent use by a single worker
// (one checkpoint per task, written by the lease holder). ListCheckpoints and
// LoadCheckpoint also support operator inspection of retained recovery evidence;
// see checkpoint_recovery.md. Retention ends at the existing ExpiresAt.
type CheckpointStore interface {
	// SaveCheckpoint persists a gate checkpoint. If a checkpoint already
	// exists for the same task_id, it is replaced (upsert semantics).
	SaveCheckpoint(ctx context.Context, checkpoint GateCheckpoint) error

	// LoadCheckpoint retrieves the checkpoint for the given task_id.
	// Returns model.ErrNotFound if no checkpoint exists.
	LoadCheckpoint(ctx context.Context, taskID string) (*GateCheckpoint, error)

	// DeleteCheckpoint removes the checkpoint for the given task_id.
	// Idempotent: returns nil if no checkpoint exists.
	DeleteCheckpoint(ctx context.Context, taskID string) error

	// ListCheckpoints returns all stored checkpoints. Used on worker startup
	// to enumerate pending checkpoints for resume or cleanup.
	ListCheckpoints(ctx context.Context) ([]GateCheckpoint, error)
}
