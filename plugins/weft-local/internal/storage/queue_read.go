package storage

import (
	"context"
	"fmt"
	"time"
)

// QueueReader is an optional, read-only view of persisted dispatch rows.
// It does not acquire, expire or repair leases.
type QueueReader interface {
	ListQueueRows(context.Context, QueueReadFilter) ([]QueueReadRow, error)
}

// QueueReadFilter contains resolved scope and storage-native predicates.
// Nil ProjectIDs means intentional all-project inventory; empty means no projects.
type QueueReadFilter struct {
	ProjectIDs []string
	TaskID     string
	Statuses   []string
	Limit      int
	Offset     int
}

// QueueReadRow preserves stored facts. Public state names are mapped by the
// plugin handler, not the store. TerminalAt is recorded by the writer that
// moved the row to a terminal status; it is nil for a row that reached a
// terminal state before that column existed, and for every non-terminal row.
// LeasedBy on a terminal row is the LAST lease holder, not a live lease.
type QueueReadRow struct {
	RunIdentityReason string
	ID                string
	TaskID            string
	Status            string
	LeasedBy          *string
	CreatedAt         time.Time
	LeasedAt          *time.Time
	LeaseExpiresAt    *time.Time
	TerminalAt        *time.Time
}

// QueueReadDataError identifies corrupt stored data without exposing its value
// or a backend query. The public handler may safely retain this row context.
type QueueReadDataError struct {
	QueueID string
	Column  string
}

func (e *QueueReadDataError) Error() string {
	return fmt.Sprintf("queue row %s: invalid %s timestamp", e.QueueID, e.Column)
}
