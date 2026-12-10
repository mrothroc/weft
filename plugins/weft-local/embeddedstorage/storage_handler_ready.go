package embeddedstorage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// readinessResult is the neutral success payload returned by the storage
// readiness handler. It names no domain entity.
type readinessResult struct {
	Ready bool `json:"ready"`
}

// pingHandler serves the neutral storage readiness method (StorageMethodPing).
// It forces the (possibly lazy) store to open/migrate WITHOUT naming any domain
// entity by running an empty transaction, then reports readiness. A store that
// cannot be opened (e.g. an incompatible/foreign local SQLite database) returns
// the underlying open error, mapped to a neutral protocol error that preserves
// the actionable detail for the operator.
//
// Like every register* helper in this package it only builds a closure and never
// touches the store at registration time, so it is safe to construct with a nil
// store when the registrar is used purely to enumerate the method catalog.
func pingHandler(store storage.Store) HandlerFunc {
	return func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		if err := storage.ReadTx(ctx, store, func(storage.Store) error { return nil }); err != nil {
			return nil, mapReadinessError(err)
		}
		return marshalEntity(readinessResult{Ready: true})
	}
}

// mapReadinessError wraps a store-open failure in a neutral protocol error. The
// underlying error text (e.g. the incompatible-database guidance) is preserved
// so the boot probe can surface it to the operator; no entity name is used.
func mapReadinessError(err error) error {
	if legacy := storeinit.LegacyStoreProtocolError(err); legacy != nil {
		return legacy
	}
	result := &ProtocolError{
		Code:    ProtocolCodeInternal,
		Message: fmt.Sprintf("storage readiness check failed: %v", err),
	}
	var backup *sqliteguard.MigrationBackupError
	if errors.As(err, &backup) {
		result.Details = map[string]any{"error_kind": "migration_backup_failed"}
	}
	return result
}
