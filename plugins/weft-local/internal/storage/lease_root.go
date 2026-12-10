package storage

import (
	"database/sql/driver"
	"path/filepath"

	"modernc.org/sqlite"
)

func init() {
	// The bound argument is canonical. Resolve legacy row labels only on a
	// string mismatch. This function is deliberately non-deterministic because
	// filesystem aliases can change between statements.
	sqlite.MustRegisterScalarFunction("weft_queue_root_matches", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		stored, storedOK := args[0].(string)
		bound, boundOK := args[1].(string)
		return storedOK && boundOK && (stored == bound || CanonicalQueueRoot(stored) == bound), nil
	})
}

// CanonicalQueueRoot resolves an absolute checkout label for queue routing.
// Empty, relative and unavailable roots retain their exact legacy scope.
func CanonicalQueueRoot(root string) string {
	if filepath.IsAbs(root) {
		if physical, err := filepath.EvalSymlinks(root); err == nil {
			return physical
		}
	}
	return root
}

// QueueSessionRoot compares a pool session's original root with a lease scope.
// Preserve exact matches for legacy grants that recorded the same spelling.
func QueueSessionRoot(leaseRoot, sessionRoot string) string {
	if leaseRoot == sessionRoot {
		return sessionRoot
	}
	return CanonicalQueueRoot(sessionRoot)
}

// LeaseRootAdmits and LeaseRootAdmissionSQL are the single owner of the root
// admission rule in Go and SQL. An empty acquisition root admits any scope;
// a rooted acquisition admits its own scope or an unscoped row/session. Session
// provenance is preserved; lease_root still records exact acquired authority.
func LeaseRootAdmits(acquisitionRoot, scopeRoot string) bool {
	return acquisitionRoot == "" || scopeRoot == "" || acquisitionRoot == scopeRoot
}

// LeaseRootAdmissionSQL applies the root admission rule to the queue's
// project_root column. The bound scope is already canonical. Retained rows
// may still use an alias, so the SQL comparator resolves those spellings.
func LeaseRootAdmissionSQL(acquisitionRoot string) (string, []any) {
	if acquisitionRoot == "" {
		return "", nil
	}
	return `(project_root='' OR weft_queue_root_matches(project_root, ?))`, []any{acquisitionRoot}
}
