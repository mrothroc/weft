package entity

import "time"

// LifecycleStage names a stage in a plugin-defined lifecycle (for example
// "todo", "claimed", "completed"). The host does not interpret the value
// directly; it routes stages to the plugin's process definition for
// validation via core/process.StateMachine and core/transition.Run.
//
// Zero value ("") means "no stage" and is used by entity kinds that do
// not have a lifecycle (e.g. immutable audit records).
type LifecycleStage string

// LifecycleOp expresses an intent to move an entity from its current
// stage to Stage. Lifecycle operations are SEPARATE from data updates
// because they have different semantics:
//
//   - Lifecycle changes write a Transition audit record.
//   - Lifecycle changes are validated against the plugin's state machine
//     (a process definition loaded via core/process).
//   - Lifecycle changes carry Reason and ActorID for the audit log.
//
// IfMatchVersion behaves identically to UpdateOp.IfMatchVersion: an
// opaque token compared for equality only; mismatch yields
// ErrConflict.
//
// Extras carries plugin-defined annotations specific to the transition
// (e.g. claim agent ID, completion summary, escalation note). The host
// forwards Extras verbatim to the provider; the provider may persist them
// alongside the audit record or fold them into the entity's Data.
//
// Providers MUST return:
//   - ErrInvalid when Stage is the zero value or equals the current stage.
//   - ErrNotFound when the referenced entity does not exist.
//   - ErrConflict on OCC mismatch.
//   - ErrProviderUnavailable when the Kind's Capabilities do not include
//     Lifecycle.
type LifecycleOp struct {
	Ref            Ref            `json:"ref"`
	Stage          LifecycleStage `json:"stage"`
	ActorID        string         `json:"actor_id,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	IfMatchVersion string         `json:"if_match_version,omitempty"`
	Extras         map[string]any `json:"extras,omitempty"`
}

// Transition is the audit-log record written by every successful
// lifecycle change. Providers emit Transitions to back History calls.
//
// Transitions are immutable: once written, the contract does not allow
// edits. Plugins that need to amend an audit entry write a new entry.
type Transition struct {
	Ref       Ref            `json:"ref"`
	FromStage LifecycleStage `json:"from_stage"`
	ToStage   LifecycleStage `json:"to_stage"`
	ActorID   string         `json:"actor_id,omitempty"`
	Reason    string         `json:"reason,omitempty"`
	At        time.Time      `json:"at"`
}
