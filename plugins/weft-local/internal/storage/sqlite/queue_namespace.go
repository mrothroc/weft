package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"github.com/google/uuid"
)

var ErrDedupNamespaceMismatch = errors.New("queue dedup namespace mismatch")

type namespaceQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func queueDedupNamespace(ctx context.Context, q namespaceQuery) (string, error) {
	var id string
	if err := q.QueryRowContext(ctx, "SELECT value FROM _weft_meta WHERE key='adhoc_store_id'").Scan(&id); err != nil {
		return "", err
	}
	if _, err := uuid.Parse(id); err != nil {
		return "", err
	}
	return "weft-local-sqlite:v1:" + id, nil
}

// DedupNamespaceID returns the existing store lineage, never a path-derived identity.
func (l *SQLiteTaskLeaser) DedupNamespaceID(ctx context.Context) (string, error) {
	if l == nil || l.db == nil {
		return "", errors.New("queue unavailable")
	}
	return queueDedupNamespace(ctx, l.db)
}
