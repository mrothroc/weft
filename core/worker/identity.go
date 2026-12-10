package worker

import (
	"time"

	"wefthq.dev/weft/core/executor"
)

// WorkerIdentity declares a worker's capabilities to a task coordinator.
type WorkerIdentity struct {
	// WorkerID is a unique identifier for this worker instance.
	WorkerID string `json:"worker_id"`

	// Engines lists the execution engines this worker supports
	// (e.g., "claude", "codex", "gemini", "stdio").
	Engines []string `json:"engines"`

	// Labels are capability labels used for task routing
	// (e.g., "gpu": "true", "region": "us-east-1"). Worker taxonomy
	// (class/shape) also travels here as opaque key/value pairs defined and
	// interpreted by the active plugin; core carries them through without
	// naming any backend or reasoning about their meaning.
	Labels map[string]string `json:"labels,omitempty"`

	// CompletionEvidenceVersions lists the evidence versions supported per engine.
	CompletionEvidenceVersions map[string][]int `json:"completion_evidence_versions,omitempty"`

	// MaxParallel is the maximum number of concurrent task leases this
	// worker can handle. Defaults to 1 if zero.
	MaxParallel int `json:"max_parallel"`

	// Version is the protocol version (e.g., "1.0").
	Version string `json:"version"`
}

// RegisterResponse is returned by Register with scheduling parameters.
type RegisterResponse struct {
	// WorkerID is the server-assigned or confirmed worker identifier.
	WorkerID string `json:"worker_id"`

	// HeartbeatInterval is how often the worker must send heartbeats.
	HeartbeatInterval time.Duration `json:"heartbeat_interval"`

	// Accepted indicates whether the registration was accepted.
	Accepted bool `json:"accepted"`
}

// HeartbeatResponse is returned by Heartbeat.
type HeartbeatResponse struct {
	LostLeases []executor.LeaseLoss `json:"lost_leases,omitempty"`
	// OK indicates the heartbeat was received successfully.
	OK bool `json:"ok"`

	// ServerTime is the coordinator's current time, useful for clock skew
	// detection.
	ServerTime time.Time `json:"server_time"`
}
