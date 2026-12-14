package sqlite

import (
	"context"
	"database/sql"

	"wefthq.dev/weft/internal/daemon/escalation"
)

const (
	inboxSDLC   = "sdlc.db"
	inboxOutbox = "sdlc.db/pending_escalations"
)

// Reapply the saved acquisition deadline even for a detached terminal.
// The transaction's lifetime remains with its original caller.
func pinInboxConnection(ctx context.Context, db *sql.DB, store string) (*sql.Conn, func(), error) {
	acquire, cancel := escalation.WithInboxBudget(ctx)
	defer cancel()
	return escalation.PinInboxConnection(acquire, db, store)
}
