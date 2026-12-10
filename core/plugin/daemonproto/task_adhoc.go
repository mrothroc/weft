package daemonproto

import (
	"encoding/json"

	"wefthq.dev/weft/core/executor"
)

// Private authority reference; these copies never mint attempts or renew leases.
type TaskAdhocAuthority struct {
	AuthorityID string              `json:"authority_id"`
	Run         executor.RunBinding `json:"run"`
	OwnerID     string              `json:"owner_id"`
	SourceRoot  string              `json:"source_root"`
	TaskRef     string              `json:"task_ref"`
	TTLNS       int64               `json:"ttl_ns"`
	CadenceNS   int64               `json:"cadence_ns"`
}
type TaskAdhocIntent struct {
	Version       int                `json:"version"`
	Authority     TaskAdhocAuthority `json:"authority"`
	BindingID     string             `json:"binding_id"`
	ReservationID string             `json:"reservation_id"`
	ActorID       string             `json:"actor_id"`
	StoreID       string             `json:"store_id"`
	Command       json.RawMessage    `json:"command"`
}
type TaskAdhocOperation struct {
	ID      string          `json:"operation_id"`
	Kind    string          `json:"kind"`
	Digest  string          `json:"request_digest"`
	Payload json.RawMessage `json:"payload"`
}
type TaskAdhocParams struct {
	Intent    TaskAdhocIntent    `json:"intent"`
	Operation TaskAdhocOperation `json:"operation"`
}
type TaskAdhocReceipt struct {
	ArtifactReason string                    `json:"artifact_reason,omitempty"`
	Artifact       *executor.ArtifactAck     `json:"artifact,omitempty"`
	Version        int                       `json:"version"`
	OperationID    string                    `json:"operation_id"`
	BindingID      string                    `json:"binding_id"`
	ReservationID  string                    `json:"reservation_id"`
	TaskRef        string                    `json:"task_ref"`
	ActorID        string                    `json:"actor_id"`
	StoreID        string                    `json:"store_id"`
	Run            executor.RunBinding       `json:"run"`
	Kind           string                    `json:"kind"`
	Digest         string                    `json:"request_digest"`
	Phase          string                    `json:"phase"`
	Refusal        string                    `json:"refusal,omitempty"`
	Event          *executor.EscalationEvent `json:"event,omitempty"`
}
