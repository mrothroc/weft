package event

// Wire-level method names and metadata keys used when routing daemon events
// through the plugin component protocol. Naming them here keeps the literals
// out of the call sites so producers and consumers cannot drift on a typo.
const (
	// EscalationNotifyMethod is the component method invoked to deliver an
	// escalation notification to an external surface.
	EscalationNotifyMethod = "notify"

	// MetadataKeyWorktreePath is the event-metadata key carrying the
	// workspace path an escalation was raised from.
	MetadataKeyWorktreePath = "worktree_path"
)
