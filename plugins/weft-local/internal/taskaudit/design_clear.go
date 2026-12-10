// Package taskaudit defines durable task-audit encodings shared by writers and readers.
package taskaudit

const (
	// DesignClearReasonPrefix introduces the reason for a needs_design -> todo clear.
	DesignClearReasonPrefix = "design cleared (not required): "
	// DesignHandoffReasonPrefix introduces the actor and reason for a consumed claim waiver.
	DesignHandoffReasonPrefix = "task claimed under audited design-authorship handoff by "
	// HandoffActorReasonSeparator separates the handoff actor from its reason.
	HandoffActorReasonSeparator = ": "
)
