package escalation

// HistoryTableName and MetadataTableName identify the current physical store.
// Diagnostic views at historical names are not data readers. Consumers needing
// direct SQL for schema verification must use this inventory.
const (
	HistoryTableName  = "decision_inbox"
	MetadataTableName = "_decision_inbox_meta"
)

// PhysicalTableNames returns the store's complete physical table inventory.
// Each call returns a fresh slice so callers can sort or extend it safely.
func PhysicalTableNames() []string {
	return []string{MetadataTableName, HistoryTableName, "escalation_owner_control", "escalation_owner_receipts"}
}
